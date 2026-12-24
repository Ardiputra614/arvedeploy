package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/store"
	"github.com/arvedeploy/arvedeploy/internal/toolchain"
)

type deleteProjectRequest struct {
	// ConfirmName must equal the project's name, as typed by the owner.
	ConfirmName string `json:"confirm_name"`
	// DeleteData also removes the app's persistent data, cache and the
	// MariaDB or PostgreSQL database ARVEDEPLOY created for it. Off by
	// default; it cannot be undone.
	DeleteData bool `json:"delete_data"`
}

// handleDeleteProject removes a project from the server: it stops the app,
// removes its nginx sites, deletes its releases, staging and logs, and its
// records. App data and the project database are only removed when
// delete_data is set. TLS certificates are never removed. Only the server
// owner may delete, by typing the project's name, and not while a deploy is
// queued or running.
func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, "only the server owner can delete a project")
		return
	}
	proj, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	var req deleteProjectRequest
	if err := decodeJSON(r, &req, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if strings.TrimSpace(req.ConfirmName) != proj.Name {
		writeError(w, http.StatusBadRequest, "type the project name exactly to confirm")
		return
	}

	deps, err := s.Store.ListDeployments(r.Context(), proj.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read deployments")
		return
	}
	for _, d := range deps {
		if !isTerminalDeployment(d.Status) {
			writeError(w, http.StatusConflict, "a deploy is still queued or running; stop it first, then delete the project")
			return
		}
	}
	unlock, err := s.Store.LockProjectTraffic(r.Context(), proj.ID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "project is busy (deploy in progress?); retry")
		return
	}
	defer unlock()

	// Read what depends on the project's records before they are gone.
	releases, err := s.Store.ListReleases(r.Context(), proj.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read releases")
		return
	}
	domains, err := s.Store.ListDomains(r.Context(), proj.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read domains")
		return
	}
	hasDatabase, hasPostgres := false, false
	if req.DeleteData {
		if hasDatabase, err = s.projectDatabaseProvisioned(r.Context(), proj.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read project environment")
			return
		}
		if hasPostgres, err = s.projectPostgresProvisioned(r.Context(), proj.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read project environment")
			return
		}
		// The data directory is shared by key; never purge one that another
		// project would still use.
		all, err := s.Store.ListProjects(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read projects")
			return
		}
		for _, other := range all {
			if other.ID != proj.ID && runtime.AppKey(other.ID) == runtime.AppKey(proj.ID) {
				writeError(w, http.StatusConflict, "another project shares this project's data folder; delete without removing data")
				return
			}
		}
	}

	// Pause first so the worker does not start the app again while we work.
	proj.Status = "paused"
	proj.UpdatedAt = time.Now().UTC()
	if err := s.Store.UpdateProject(r.Context(), proj); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to pause the project")
		return
	}

	s.terminals().CloseProject(proj.ID, "project_deleted")
	if s.Runtime != nil {
		if proj.Preset.IsNative() {
			stopErr := s.Runtime.StopProjectProcesses(proj.ID)
			for _, rel := range releases {
				if stopErr != nil {
					break
				}
				stopErr = s.Runtime.StopReleaseProcess(proj.ID, rel.ID)
			}
			if stopErr != nil {
				s.Logger.Error("delete project: stop app", "project", proj.ID, "error", stopErr)
				writeError(w, http.StatusInternalServerError, "could not stop the app; nothing was deleted")
				return
			}
		} else if err := s.Runtime.ClearStaticSymlink(proj.ID); err != nil {
			s.Logger.Warn("delete project: clear static link", "project", proj.ID, "error", err)
		}
	}
	if s.Switcher != nil {
		for _, d := range domains {
			if err := s.Switcher.RemoveDomain(r.Context(), proj, d.Hostname); err != nil {
				s.Logger.Error("delete project: remove nginx site", "project", proj.ID, "domain", d.Hostname, "error", err)
				writeError(w, http.StatusInternalServerError, "the app is stopped, but the nginx site for "+d.Hostname+" could not be removed; try again")
				return
			}
		}
	}
	if s.Runtime != nil {
		if err := s.Runtime.RemoveProjectFiles(proj.ID); err != nil {
			s.Logger.Error("delete project: remove files", "project", proj.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "the app is stopped, but its release files could not be removed; try again")
			return
		}
	}

	var dataWarnings []string
	if req.DeleteData {
		if s.Runtime != nil {
			if err := s.Runtime.PurgeProjectData(r.Context(), proj.ID); err != nil {
				s.Logger.Error("delete project: purge data", "project", proj.ID, "error", err)
				writeError(w, http.StatusInternalServerError, "the app is stopped and its releases are removed, but its data could not be removed; try again")
				return
			}
		}
		if hasPostgres {
			if s.Toolchains == nil {
				dataWarnings = append(dataWarnings, "the PostgreSQL database was not removed (database tools are not available)")
			} else if err := s.Toolchains.DropPostgresDatabase(r.Context(), runtime.AppKey(proj.ID)); err != nil {
				if errors.Is(err, toolchain.ErrPostgresMissing) {
					dataWarnings = append(dataWarnings, "the PostgreSQL database was not removed because PostgreSQL is not running")
				} else {
					s.Logger.Error("delete project: drop postgres database", "project", proj.ID, "error", err)
					writeError(w, http.StatusInternalServerError, "the app's files are removed, but its PostgreSQL database could not be removed; try again")
					return
				}
			}
		}
		if hasDatabase {
			if s.Toolchains == nil {
				dataWarnings = append(dataWarnings, "the MariaDB database was not removed (database tools are not available)")
			} else if err := s.Toolchains.DropDatabase(r.Context(), runtime.AppKey(proj.ID)); err != nil {
				if errors.Is(err, toolchain.ErrDatabaseServerMissing) {
					dataWarnings = append(dataWarnings, "the MariaDB database was not removed because MariaDB is not running")
				} else {
					s.Logger.Error("delete project: drop database", "project", proj.ID, "error", err)
					writeError(w, http.StatusInternalServerError, "the app's files are removed, but its database could not be removed; try again")
					return
				}
			}
		}
	}

	if req.DeleteData {
		if err := os.RemoveAll(s.backupDir(proj.ID)); err != nil {
			dataWarnings = append(dataWarnings, "the database backups could not be removed")
		}
	}

	if err := s.Store.DeleteProject(r.Context(), proj.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.Logger.Error("delete project: records", "project", proj.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "the app is removed from the server, but its records could not be deleted; try again")
		return
	}

	meta, _ := json.Marshal(map[string]any{
		"name": proj.Name, "slug": proj.Slug, "delete_data": req.DeleteData,
		"domains": len(domains), "releases": len(releases),
	})
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "project.delete", ResourceType: "project",
		ResourceID: proj.ID, MetadataJSON: string(meta), CreatedAt: time.Now().UTC(),
	})
	resp := map[string]any{"status": "deleted"}
	if len(dataWarnings) > 0 {
		resp["warnings"] = dataWarnings
	}
	writeJSON(w, http.StatusOK, resp)
}
