package api

import (
	"net/http"
	"path"
	"regexp"
	"strings"

	"github.com/arvedeploy/arvedeploy/internal/rbac"
)

// EnvTemplateVar is one variable suggested by the repository's .env.example.
type EnvTemplateVar struct {
	Key     string `json:"key"`
	Value   string `json:"value"`
	Comment string `json:"comment,omitempty"`
}

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ParseEnvFile reads KEY=VALUE lines (.env syntax: comments, "export ",
// quoted values). The comment block right above a key is kept as its hint.
func ParseEnvFile(content string) []EnvTemplateVar {
	var out []EnvTemplateVar
	seen := map[string]bool{}
	comment := ""
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" {
			comment = ""
			continue
		}
		if strings.HasPrefix(line, "#") {
			c := strings.TrimSpace(strings.TrimLeft(line, "#"))
			if comment == "" {
				comment = c
			} else if len(comment) < 200 {
				comment += " " + c
			}
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !envKeyRe.MatchString(key) || seen[key] || strings.HasPrefix(key, "ARVEDEPLOY_") {
			comment = ""
			continue
		}
		val = strings.TrimSpace(val)
		if len(val) >= 2 && (val[0] == '"' && val[len(val)-1] == '"' || val[0] == '\'' && val[len(val)-1] == '\'') {
			val = val[1 : len(val)-1]
		} else if i := strings.Index(val, " #"); i >= 0 {
			val = strings.TrimSpace(val[:i])
		}
		seen[key] = true
		out = append(out, EnvTemplateVar{Key: key, Value: val, Comment: comment})
		comment = ""
	}
	return out
}

// handleEnvTemplate returns the variables of the repository's .env.example
// (or .env.sample / .env.dist), also next to a Go module or frontend in a
// subfolder, at the project's branch. Nothing is saved.
func (s *Server) handleEnvTemplate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.authorize(r, rbac.PermEnvManage, id); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	proj, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	if proj.RepoFullName == "" {
		writeJSON(w, http.StatusOK, map[string]any{"found": false})
		return
	}
	owner, name, _ := strings.Cut(proj.RepoFullName, "/")
	token := ""
	installationID := proj.GitHubInstallationID
	if installationID == 0 {
		installationID = s.resolveInstallationForRepo(r.Context(), proj.RepoFullName)
	}
	if installationID > 0 {
		token, _ = s.installationToken(r.Context(), installationID)
	} else if t, err := s.decryptGitHubToken(r.Context()); err == nil {
		token = t
	}
	dirs := []string{""}
	if t := strings.TrimPrefix(proj.BuildTarget, "./"); proj.BuildTarget != "" && t != "." {
		// e.g. ./backend/cmd/server -> backend
		dirs = append(dirs, strings.SplitN(t, "/", 2)[0])
	}
	client := s.githubClient()
	for _, dir := range dirs {
		for _, f := range []string{".env.example", ".env.sample", ".env.dist", "env.example"} {
			p := path.Join(dir, f)
			content, err := client.RepoFile(r.Context(), token, owner, name, p, proj.Branch)
			if err != nil {
				continue
			}
			writeJSON(w, http.StatusOK, map[string]any{"found": true, "file": p, "vars": ParseEnvFile(content)})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"found": false})
}
