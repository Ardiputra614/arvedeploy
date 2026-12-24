package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/toolchain"
)

func (s *Server) handleListToolchains(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authorize(r, rbac.PermMonitoringRead, ""); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if s.Toolchains == nil {
		writeError(w, http.StatusNotImplemented, "toolchain management is not available on this server")
		return
	}
	list, err := s.Toolchains.Status(r.Context())
	if err != nil {
		s.Logger.Warn("toolchain status failed", "error", err)
		writeError(w, http.StatusBadGateway, "could not read toolchain status")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"toolchains": list})
}

// handleInstallToolchain starts a pinned, checksum-verified install. Source
// builds also install a missing toolchain on demand; this is for doing it
// ahead of the first deploy or repairing a failed install.
func (s *Server) handleInstallToolchain(w http.ResponseWriter, r *http.Request) {
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if s.Toolchains == nil {
		writeError(w, http.StatusNotImplemented, "toolchain management is not available on this server")
		return
	}
	name := r.PathValue("name")
	switch err := s.Toolchains.Install(name); {
	case errors.Is(err, toolchain.ErrUnknown):
		writeError(w, http.StatusBadRequest, "unknown toolchain; expected go, node, php, mariadb or pgclient")
		return
	case errors.Is(err, toolchain.ErrBusy):
		writeError(w, http.StatusConflict, "an install of this toolchain is already running")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "could not start the install")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "toolchain.install",
		ResourceType: "toolchain", ResourceID: name, MetadataJSON: fmt.Sprintf(`{"name":%q}`, name),
		CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "installing", "name": name})
}
