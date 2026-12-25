package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
)

// handleProjectAutoDeploy turns deploy-on-push for one project on or off.
// Manual deploys, and deployments already queued, are not affected.
func (s *Server) handleProjectAutoDeploy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermProjectUpdate, id)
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
	if err := s.Store.SetProjectAutoDeploy(r.Context(), id, *req.Enabled); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save auto deploy setting")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "project.auto_deploy", ResourceType: "project",
		ResourceID: id, MetadataJSON: fmt.Sprintf(`{"enabled":%t}`, *req.Enabled), CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]bool{"auto_deploy": *req.Enabled})
}
