package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/acme"
	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// ACMEEmail returns the Let's Encrypt contact email in effect right now:
// ARVEDEPLOY_ACME_EMAIL when set, otherwise the address saved from the
// dashboard. It is read on every call so a change needs no restart.
func (s *Server) ACMEEmail(ctx context.Context) (string, error) {
	email, _, err := store.ACMEEmail(ctx, s.Store, s.Cfg.ACMEEmail)
	return email, err
}

// handleGetHTTPSSettings reports whether HTTPS can be requested. Every
// signed-in user may see whether an email is set (the Domain tab needs it);
// only server managers see the address itself and may change it.
func (s *Server) handleGetHTTPSSettings(w http.ResponseWriter, r *http.Request) {
	email, source, err := store.ACMEEmail(r.Context(), s.Store, s.Cfg.ACMEEmail)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read settings")
		return
	}
	_, manageErr := s.authorize(r, rbac.PermServerManage, "")
	canManage := manageErr == nil
	resp := map[string]any{
		"ssl_mode":   s.Cfg.SSLMode,
		"email_set":  email != "",
		"source":     source,
		"can_edit":   canManage && source != "env",
		"can_manage": canManage,
	}
	if canManage {
		resp["acme_email"] = email
	}
	writeJSON(w, http.StatusOK, resp)
}

// handlePutHTTPSSettings saves the Let's Encrypt contact email. The API and
// worker read it on every certificate request, so no restart is needed.
func (s *Server) handlePutHTTPSSettings(w http.ResponseWriter, r *http.Request) {
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	var req struct {
		ACMEEmail string `json:"acme_email"`
	}
	if err := decodeJSON(r, &req, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(s.Cfg.ACMEEmail) != "" {
		writeError(w, http.StatusConflict, "the Let's Encrypt email is set by ARVEDEPLOY_ACME_EMAIL in /etc/arvedeploy/arvedeploy.env; change it there")
		return
	}
	email := strings.TrimSpace(req.ACMEEmail)
	if email != "" && !acme.ValidEmail(email) {
		writeError(w, http.StatusBadRequest, "invalid email address")
		return
	}
	if err := s.Store.SetSetting(r.Context(), store.SettingACMEEmail, email, actorID); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save settings")
		return
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "settings.acme_email",
		ResourceType: "settings", ResourceID: store.SettingACMEEmail,
		MetadataJSON: fmt.Sprintf(`{"set":%t}`, email != ""), CreatedAt: time.Now().UTC(),
	})
	s.handleGetHTTPSSettings(w, r)
}
