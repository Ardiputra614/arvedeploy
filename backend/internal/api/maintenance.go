package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
)

// handleProjectMaintenance turns a project's maintenance page on or off. Only
// this project's nginx sites are rewritten; the app keeps running and nothing
// is rebuilt.
func (s *Server) handleProjectMaintenance(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermDeployTrigger, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(r, &req, 1024); err != nil || req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "invalid payload: enabled is required")
		return
	}
	if _, err := s.Store.GetProject(r.Context(), id); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	if s.Switcher == nil {
		writeError(w, http.StatusNotImplemented, "traffic switching is not configured")
		return
	}
	unlock, err := s.Store.LockProjectTraffic(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "project is busy (deploy in progress?); retry")
		return
	}
	defer unlock()
	// Read again under the lock: it may have changed while we waited.
	proj, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	rel, err := s.Store.GetActiveRelease(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusConflict, "project has no active release; deploy it first")
		return
	}
	domains, err := s.Store.ListDomains(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list domains")
		return
	}
	if len(domains) == 0 {
		writeError(w, http.StatusConflict, "project has no domain; add one first")
		return
	}

	// Once nginx is being rewritten, finish even if the browser goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	previous := proj.Maintenance
	if err := s.Store.SetProjectMaintenance(ctx, id, *req.Enabled); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save maintenance mode")
		return
	}
	proj.Maintenance = *req.Enabled
	if err := s.Switcher.Switch(ctx, proj, rel); err != nil {
		s.Logger.Error("maintenance switch failed", "project", id, "enabled", *req.Enabled, "error", err)
		// Put back the old mode on every domain already rewritten.
		proj.Maintenance = previous
		if restoreErr := s.Store.SetProjectMaintenance(ctx, id, previous); restoreErr != nil {
			s.Logger.Error("restore maintenance mode failed", "project", id, "error", restoreErr)
		} else if restoreErr := s.Switcher.Switch(ctx, proj, rel); restoreErr != nil {
			s.Logger.Error("restore nginx after maintenance failure", "project", id, "error", restoreErr)
		}
		writeError(w, http.StatusInternalServerError, "failed to update nginx; maintenance mode unchanged")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(ctx, &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "project.maintenance", ResourceType: "project",
		ResourceID: id, MetadataJSON: fmt.Sprintf(`{"enabled":%t}`, *req.Enabled), CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"maintenance": *req.Enabled})
}
