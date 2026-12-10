package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/arvedeploy/arvedeploy/internal/build"
	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
)

// handleDetectFramework suggests the preset, output folder, Go package and
// health check for a repository before it is imported. Private repositories
// are read with the GitHub App (or legacy token); public ones work without.
func (s *Server) handleDetectFramework(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authorize(r, rbac.PermProjectCreate, ""); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	if err := build.ValidateRepoFullName(repo); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ref := strings.TrimSpace(q.Get("branch"))
	if ref != "" {
		if err := build.ValidateBranch(ref); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	owner, name, _ := strings.Cut(repo, "/")
	token := ""
	installationID, _ := strconv.ParseInt(q.Get("installation_id"), 10, 64)
	if installationID == 0 {
		installationID = s.resolveInstallationForRepo(r.Context(), repo)
	}
	if installationID > 0 {
		token, _ = s.installationToken(r.Context(), installationID)
	} else if t, err := s.decryptGitHubToken(r.Context()); err == nil {
		token = t
	}
	d, err := s.githubClient().DetectRepo(r.Context(), token, owner, name, ref)
	if err != nil {
		if errors.Is(err, github.ErrNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"detected": false})
			return
		}
		s.Logger.Warn("framework detection failed", "repo", repo, "error", err)
		writeJSON(w, http.StatusOK, map[string]any{"detected": false, "error": "repository could not be read"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"detected": true, "detection": d})
}
