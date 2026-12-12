package api

import (
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
)

// handleAppLogs returns the end of a native release's stdout/stderr log, so
// the panel can show why a live app fails without a shell on the server.
//
// Application logs can carry secrets (a DSN in a connection error, a token in
// a request dump), so this needs env:manage, the same people who can already
// set those values, and every Environment value of the project that appears
// in the log is masked before it leaves the server.
func (s *Server) handleAppLogs(w http.ResponseWriter, r *http.Request) {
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
	if !proj.Preset.IsNative() {
		writeError(w, http.StatusBadRequest, "project ini tidak menjalankan proses, jadi tidak punya log aplikasi")
		return
	}
	releases, err := s.Store.ListReleases(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list releases")
		return
	}
	sort.SliceStable(releases, func(i, j int) bool { return releases[i].CreatedAt.After(releases[j].CreatedAt) })
	if len(releases) > 10 {
		releases = releases[:10]
	}
	type releaseRef struct {
		ID        string    `json:"id"`
		IsActive  bool      `json:"is_active"`
		CreatedAt time.Time `json:"created_at"`
	}
	refs := make([]releaseRef, 0, len(releases))
	chosen := ""
	want := r.URL.Query().Get("release")
	for _, rel := range releases {
		refs = append(refs, releaseRef{ID: rel.ID, IsActive: rel.IsActive, CreatedAt: rel.CreatedAt})
		switch {
		case want != "" && rel.ID == want:
			chosen = rel.ID
		case want == "" && rel.IsActive:
			chosen = rel.ID
		}
	}
	if want != "" && chosen == "" {
		writeError(w, http.StatusNotFound, "release not found")
		return
	}
	if chosen == "" && len(refs) > 0 {
		chosen = refs[0].ID
	}
	resp := map[string]any{"release_id": chosen, "releases": refs, "lines": []string{}}
	w.Header().Set("Cache-Control", "no-store")
	if chosen == "" {
		writeJSON(w, http.StatusOK, resp)
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if n <= 0 {
		n = 500
	}
	if n > 2000 {
		n = 2000
	}
	logData, err := s.Runtime.ReadAppLog(id, chosen, n)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeJSON(w, http.StatusOK, resp)
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to read app log")
		return
	}
	secrets, err := s.envSecrets(r, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read environment")
		return
	}
	masker := secretMasker(secrets)
	for i, l := range logData.Lines {
		logData.Lines[i] = masker.Replace(l)
	}
	resp["lines"] = logData.Lines
	resp["size"] = logData.Size
	resp["updated_at"] = logData.UpdatedAt
	resp["truncated"] = logData.Truncated
	writeJSON(w, http.StatusOK, resp)
}

// envSecrets returns every decrypted Environment value of the project (build
// and runtime scope) worth masking, plus the password of any URL value.
func (s *Server) envSecrets(r *http.Request, projectID string) ([]string, error) {
	vars, err := s.Store.ListEnvVars(r.Context(), projectID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ev := range vars {
		if len(s.MasterKey) != 32 {
			return nil, errors.New("master key is unavailable")
		}
		plain, err := crypto.DecryptAESGCM(s.MasterKey, ev.Ciphertext)
		if err != nil {
			return nil, err
		}
		v := string(plain)
		out = append(out, v)
		if u, err := url.Parse(v); err == nil && u.User != nil {
			if p, ok := u.User.Password(); ok {
				out = append(out, p, url.QueryEscape(p))
			}
		}
	}
	return out, nil
}

// secretMasker replaces each secret with a fixed mask. Values shorter than 6
// characters (PORT, true, production) are left alone: masking them would hide
// ordinary words in the log and protects nothing.
func secretMasker(secrets []string) *strings.Replacer {
	seen := map[string]bool{}
	var keep []string
	for _, v := range secrets {
		v = strings.TrimSpace(v)
		if len(v) < 6 || seen[v] {
			continue
		}
		seen[v] = true
		keep = append(keep, v)
	}
	// Longest first so a secret that contains another is masked whole.
	sort.Slice(keep, func(i, j int) bool { return len(keep[i]) > len(keep[j]) })
	pairs := make([]string, 0, 2*len(keep))
	for _, v := range keep {
		pairs = append(pairs, v, "••••••")
	}
	return strings.NewReplacer(pairs...)
}
