package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
)

const (
	errTOTPRequired = "totp_required"
	errTOTPInvalid  = "wrong or expired code"
	errTOTPLimit    = "too many wrong codes; try again in 15 minutes"
)

// dummyHash is compared when an account does not exist or has no password, so
// the answer takes as long as for a real account.
var dummyHash = sync.OnceValue(func() string {
	random, err := crypto.RandomHex(16)
	if err != nil {
		return ""
	}
	hash, _ := crypto.HashPassword(random)
	return hash
})

func verifyLoginPassword(password, hash string) bool {
	if hash == "" {
		crypto.VerifyPassword(password, dummyHash())
		return false
	}
	return crypto.VerifyPassword(password, hash)
}

func (s *Server) auditLoginFailed(r *http.Request, email, step string) {
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: "-", Action: "auth.login_failed",
		ResourceType: "user", ResourceID: email, MetadataJSON: fmt.Sprintf(`{"step":%q}`, step), CreatedAt: time.Now().UTC(),
	})
}

// checkTOTP verifies and uses up an authenticator code. It returns 0 when the
// code is right, otherwise the HTTP status and message to answer with.
func (s *Server) checkTOTP(r *http.Request, user *models.User, code string) (int, string) {
	if !s.CodeFails.Allow(user.ID) {
		return http.StatusTooManyRequests, errTOTPLimit
	}
	secret, err := crypto.DecryptAESGCM(s.MasterKey, user.TOTPSecret)
	if err != nil {
		s.Logger.Error("authenticator secret is unreadable", "user", user.ID, "error", err)
		return http.StatusInternalServerError, "authenticator setup is unreadable; run: arvedeploy 2fa-off"
	}
	step, ok := crypto.VerifyTOTP(secret, code, time.Now())
	if ok {
		if ok, err = s.Store.UseTOTPStep(r.Context(), user.ID, step); err != nil {
			return http.StatusInternalServerError, "failed to check the code"
		}
	}
	if !ok {
		return http.StatusUnauthorized, errTOTPInvalid
	}
	s.CodeFails.Reset(user.ID)
	return 0, ""
}

// totpUser loads the signed-in user and checks the password sent with a
// change to the second step, so an open session alone cannot change it.
func (s *Server) totpUser(w http.ResponseWriter, r *http.Request, password string) (*models.User, bool) {
	userID, _ := r.Context().Value(ctxUserIDKey).(string)
	user, err := s.Store.GetUserByID(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusNotFound, "user not found")
		return nil, false
	}
	if user.PasswordHash == "" {
		writeError(w, http.StatusBadRequest, "this account signs in with GitHub; turn on two-factor authentication on GitHub")
		return nil, false
	}
	key := strings.ToLower(user.Email)
	if !s.PasswordFails.Allow(key) {
		writeError(w, http.StatusTooManyRequests, "too many wrong passwords; try again in 15 minutes")
		return nil, false
	}
	if !crypto.VerifyPassword(password, user.PasswordHash) {
		writeError(w, http.StatusForbidden, "wrong password")
		return nil, false
	}
	s.PasswordFails.Reset(key)
	return user, true
}

func (s *Server) auditTOTP(r *http.Request, userID, action string) {
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: userID, Action: action,
		ResourceType: "user", ResourceID: userID, MetadataJSON: "{}", CreatedAt: time.Now().UTC(),
	})
}

// handleTOTPSetup creates a new secret. Logins ask for a code only after
// handleTOTPEnable has seen a correct one.
func (s *Server) handleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	user, ok := s.totpUser(w, r, req.Password)
	if !ok {
		return
	}
	if user.TOTPEnabled {
		writeError(w, http.StatusConflict, "two-step login is already on")
		return
	}
	secret, err := crypto.NewTOTPSecret()
	if err == nil {
		var sealed []byte
		if sealed, err = crypto.EncryptAESGCM(s.MasterKey, secret); err == nil {
			err = s.Store.SetUserTOTP(r.Context(), user.ID, sealed, false)
		}
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start two-step login setup")
		return
	}
	text := crypto.TOTPSecretText(secret)
	uri := "otpauth://totp/" + url.PathEscape("ARVEDEPLOY:"+user.Email) + "?secret=" + text + "&issuer=ARVEDEPLOY"
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"secret": text, "uri": uri})
}

func (s *Server) handleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &req, 1024); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	userID, _ := r.Context().Value(ctxUserIDKey).(string)
	user, err := s.Store.GetUserByID(r.Context(), userID)
	if err != nil {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	if user.TOTPEnabled || len(user.TOTPSecret) == 0 {
		writeError(w, http.StatusConflict, "start the setup first")
		return
	}
	if status, msg := s.checkTOTP(r, user, req.Code); status != 0 {
		if status == http.StatusUnauthorized {
			status = http.StatusBadRequest // the session itself is fine
		}
		writeError(w, status, msg)
		return
	}
	if err := s.Store.SetUserTOTP(r.Context(), user.ID, user.TOTPSecret, true); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to turn on two-step login")
		return
	}
	s.auditTOTP(r, user.ID, "auth.totp_enabled")
	writeJSON(w, http.StatusOK, map[string]bool{"totp_enabled": true})
}

func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decodeJSON(r, &req, 4096); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request payload")
		return
	}
	user, ok := s.totpUser(w, r, req.Password)
	if !ok {
		return
	}
	if !user.TOTPEnabled {
		writeError(w, http.StatusConflict, "two-step login is off")
		return
	}
	if status, msg := s.checkTOTP(r, user, req.Code); status != 0 {
		if status == http.StatusUnauthorized {
			status = http.StatusBadRequest
		}
		writeError(w, status, msg)
		return
	}
	if err := s.Store.SetUserTOTP(r.Context(), user.ID, nil, false); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to turn off two-step login")
		return
	}
	s.auditTOTP(r, user.ID, "auth.totp_disabled")
	writeJSON(w, http.StatusOK, map[string]bool{"totp_enabled": false})
}
