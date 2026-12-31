package api

import (
	"net/http"

	"github.com/arvedeploy/arvedeploy/internal/access"
)

// handleAccessCheck answers nginx's auth_request for a panel behind Cloudflare
// Access: 204 lets the request through, 403 refuses it.
func (s *Server) handleAccessCheck(w http.ResponseWriter, r *http.Request) {
	if s.Access == nil || s.Access.Check(r.Context(), r.Header.Get(access.Header)) != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAccessStatus(w http.ResponseWriter, _ *http.Request) {
	var st access.Status
	if s.Access != nil {
		st = s.Access.Status()
	}
	writeJSON(w, http.StatusOK, st)
}
