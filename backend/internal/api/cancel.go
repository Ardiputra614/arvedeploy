package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// handleCancelDeployment stops a queued or running deployment. A queued one is
// cancelled at once; a running one is stopped by the worker within a few
// seconds, which also stops its candidate process and removes its build. The
// active release keeps serving traffic. Once the traffic switch has started
// the deployment runs to the end.
func (s *Server) handleCancelDeployment(w http.ResponseWriter, r *http.Request) {
	depID := r.PathValue("id")
	dep, err := s.Store.GetDeployment(r.Context(), depID)
	if err != nil {
		writeError(w, http.StatusNotFound, "deployment not found")
		return
	}
	actorID, err := s.authorize(r, rbac.PermDeployTrigger, dep.ProjectID)
	if err != nil {
		// Do not reveal whether a deployment exists in another tenant.
		writeError(w, http.StatusNotFound, "deployment not found")
		return
	}
	result, err := s.Store.CancelDeployment(r.Context(), dep.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "deployment not found")
		return
	case errors.Is(err, store.ErrNotCancellable):
		writeError(w, http.StatusConflict, "deployment already finished")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "failed to stop deployment")
		return
	}
	if result == store.CancelDone {
		_ = s.Store.AppendDeploymentLog(r.Context(), &models.DeploymentLog{
			DeploymentID: dep.ID,
			Level:        "warn",
			Message:      "Deployment stopped by user before it ran",
			CreatedAt:    time.Now().UTC(),
		})
	}
	audID, _ := crypto.RandomHex(8)
	meta, _ := json.Marshal(map[string]string{"deployment_id": dep.ID, "result": string(result)})
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "deployment.cancel", ResourceType: "project",
		ResourceID: dep.ProjectID, MetadataJSON: string(meta), CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusAccepted, map[string]string{"status": string(result)})
}
