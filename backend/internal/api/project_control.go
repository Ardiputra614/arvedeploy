package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
)

// handleProjectControl restarts, stops or starts the active release of a
// native project. Restart re-reads Environment variables; it stops the
// process first, so expect a few seconds without the app. (A new deploy is
// the zero-downtime path.) Stop pauses the project so the worker's
// reconcile loop does not start it again.
func (s *Server) handleProjectControl(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		actorID, err := s.authorize(r, rbac.PermDeployTrigger, id)
		if err != nil {
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		proj, err := s.Store.GetProject(r.Context(), id)
		if err != nil {
			writeError(w, http.StatusNotFound, "project not found")
			return
		}
		if !proj.Preset.IsNative() {
			writeError(w, http.StatusBadRequest, "static projects are served by nginx and have no process to "+action)
			return
		}
		if s.Runtime == nil || s.Switcher == nil {
			writeError(w, http.StatusNotImplemented, "runtime control is not configured")
			return
		}
		rel, err := s.Store.GetActiveRelease(r.Context(), proj.ID)
		if err != nil {
			writeError(w, http.StatusConflict, "project has no active release; deploy it first")
			return
		}
		unlock, err := s.Store.LockProjectTraffic(r.Context(), proj.ID)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "project is busy (deploy in progress?); retry")
			return
		}
		defer unlock()

		switch action {
		case "stop":
			if err := s.Runtime.StopReleaseProcess(proj.ID, rel.ID); err != nil {
				s.Logger.Error("stop project failed", "project", proj.ID, "error", err)
				writeError(w, http.StatusInternalServerError, "failed to stop the app")
				return
			}
			proj.Status = "paused"
		case "restart", "start":
			if action == "restart" {
				if err := s.Runtime.StopReleaseProcess(proj.ID, rel.ID); err != nil {
					s.Logger.Warn("stop before restart failed", "project", proj.ID, "error", err)
				}
			}
			if err := s.startRelease(r.Context(), proj, rel); err != nil {
				s.Logger.Error("start project failed", "project", proj.ID, "action", action, "error", err)
				writeError(w, http.StatusInternalServerError, "failed to start the app: "+err.Error())
				return
			}
			proj.Status = "active"
		}
		proj.UpdatedAt = time.Now().UTC()
		if err := s.Store.UpdateProject(r.Context(), proj); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to save project status")
			return
		}
		audID, _ := crypto.RandomHex(8)
		_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
			ID: "aud_" + audID, ActorID: actorID, Action: "project." + action, ResourceType: "project",
			ResourceID: proj.ID, MetadataJSON: fmt.Sprintf(`{"release_id":%q}`, rel.ID), CreatedAt: time.Now().UTC(),
		})
		writeJSON(w, http.StatusOK, map[string]string{"status": proj.Status})
	}
}

// startRelease runs rel (if it is not running) and points traffic at it.
func (s *Server) startRelease(ctx context.Context, proj *models.Project, rel *models.Release) error {
	entrypoint := runtime.ParseManifestEntrypoint(rel.ManifestJSON)
	if entrypoint == "" {
		detected, err := runtime.DetectEntrypoint(rel.ArtifactPath)
		if err != nil {
			return fmt.Errorf("release has no entrypoint")
		}
		entrypoint = detected
	}
	env, err := s.runtimeEnv(ctx, proj.ID)
	if err != nil {
		return fmt.Errorf("load environment: %w", err)
	}
	state, err := s.Runtime.EnsureProcess(ctx, proj.ID, rel.ID, rel.ArtifactPath, entrypoint, env)
	if err != nil {
		return err
	}
	if state.Port != rel.Port {
		rel.Port = state.Port
		if err := s.Store.UpdateRelease(ctx, rel); err != nil {
			return fmt.Errorf("save release port: %w", err)
		}
	}
	return s.Switcher.Switch(ctx, proj, rel)
}
