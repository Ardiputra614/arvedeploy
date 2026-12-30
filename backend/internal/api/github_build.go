package api

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
)

//go:embed ci_workflow.yml
var ciWorkflow string

// workflowPath is the project's workflow file. The name holds the slug so
// several projects can share one repository.
func workflowPath(p *models.Project) string {
	return ".github/workflows/arvedeploy-" + p.Slug + ".yml"
}

// errNeedsHTTPS: the build and its variables must not cross the internet in
// the clear.
var errNeedsHTTPS = errors.New("build di GitHub butuh panel dengan HTTPS. Jalankan: sudo arvedeploy panel https DOMAIN, lalu buka panel lewat alamat https")

// ciPanelURL is the address GitHub sends builds to: the one the owner has the
// panel open at, which is known to work, else ARVEDEPLOY_PUBLIC_URL.
func (s *Server) ciPanelURL(origin string) (string, error) {
	for _, v := range []string{origin, s.Cfg.PublicURL} {
		u, err := url.Parse(v)
		if err == nil && u.Scheme == "https" && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == "" && validOriginHost.MatchString(u.Host) {
			return "https://" + u.Host, nil
		}
	}
	return "", errNeedsHTTPS
}

// githubRunner is the runner closest to this server, so binaries and native
// modules built there run here.
func githubRunner() string {
	name := "ubuntu-24.04"
	if data, err := os.ReadFile("/etc/os-release"); err == nil && strings.Contains(string(data), `VERSION_ID="22.04"`) {
		name = "ubuntu-22.04"
	}
	if goruntime.GOARCH == "arm64" {
		name += "-arm"
	}
	return name
}

func renderWorkflow(p *models.Project, panelURL string) string {
	return strings.NewReplacer(
		"@@SLUG@@", p.Slug, "@@BRANCH@@", p.Branch, "@@PROJECT@@", p.ID,
		"@@URL@@", panelURL, "@@RUNNER@@", githubRunner(),
	).Replace(ciWorkflow)
}

type githubBuildView struct {
	Mode string `json:"mode"`
	// Error says why the workflow cannot be shown (no HTTPS).
	Error   string `json:"error,omitempty"`
	Path    string `json:"path,omitempty"`
	Content string `json:"content,omitempty"`
	// Installed: yes, no, outdated or unknown (repository not readable).
	Installed  string `json:"installed,omitempty"`
	InstallURL string `json:"install_url,omitempty"`
	EditURL    string `json:"edit_url,omitempty"`
	RunURL     string `json:"run_url,omitempty"`
}

func (s *Server) githubBuildView(ctx context.Context, p *models.Project, origin string) githubBuildView {
	v := githubBuildView{Mode: p.BuildMode, Path: workflowPath(p)}
	panel, err := s.ciPanelURL(origin)
	if err != nil {
		v.Error = err.Error()
		return v
	}
	repo := "https://github.com/" + p.RepoFullName
	v.Content = renderWorkflow(p, panel)
	v.InstallURL = repo + "/new/" + p.Branch + "?" + url.Values{"filename": {v.Path}, "value": {v.Content}}.Encode()
	v.EditURL = repo + "/edit/" + p.Branch + "/" + v.Path
	v.RunURL = repo + "/actions/workflows/" + strings.TrimPrefix(v.Path, ".github/workflows/")
	current, err := s.readWorkflow(ctx, p, p.Branch)
	switch {
	case errors.Is(err, github.ErrNotFound):
		v.Installed = "no"
	case err != nil:
		v.Installed = "unknown"
	case strings.TrimSpace(strings.ReplaceAll(current, "\r\n", "\n")) == strings.TrimSpace(v.Content):
		v.Installed = "yes"
	default:
		v.Installed = "outdated"
	}
	return v
}

// readWorkflow reads the project's workflow file at ref. github.ErrNotFound
// means the repository was readable and the file is not there.
func (s *Server) readWorkflow(ctx context.Context, p *models.Project, ref string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var token string
	var err error
	if p.GitHubInstallationID > 0 {
		token, err = s.installationToken(ctx, p.GitHubInstallationID)
	} else {
		token, err = s.decryptGitHubToken(ctx)
	}
	if err != nil {
		return "", fmt.Errorf("no GitHub access: %v", err)
	}
	owner, name, _ := strings.Cut(p.RepoFullName, "/")
	return s.githubClient().RepoFile(ctx, token, owner, name, workflowPath(p), ref)
}

func (s *Server) handleGetGitHubBuild(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.authorize(r, rbac.PermProjectUpdate, id); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	p, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	if p.RepoFullName == "" {
		writeError(w, http.StatusBadRequest, "project has no GitHub repository")
		return
	}
	writeJSON(w, http.StatusOK, s.githubBuildView(r.Context(), p, r.URL.Query().Get("origin")))
}

// handleProjectBuildMode chooses where the project is built. Switching ends a
// deployment that still waits for GitHub; the active release is not touched.
func (s *Server) handleProjectBuildMode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermProjectUpdate, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if err := decodeJSON(r, &req, 1024); err != nil || (req.Mode != models.BuildModeServer && req.Mode != models.BuildModeGitHub) {
		writeError(w, http.StatusBadRequest, "invalid payload: mode must be server or github")
		return
	}
	p, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	if req.Mode == models.BuildModeGitHub {
		if p.RepoFullName == "" {
			writeError(w, http.StatusBadRequest, "project has no GitHub repository")
			return
		}
		if _, err := s.ciPanelURL(r.Header.Get("Origin")); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if err := s.Store.SetProjectBuildMode(r.Context(), id, req.Mode); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save build mode")
		return
	}
	if deps, err := s.Store.ListDeployments(r.Context(), id); err == nil && req.Mode != p.BuildMode {
		for _, d := range deps {
			if d.Status == models.StatusQueued && d.Phase == models.PhaseGitHubBuild {
				_, _ = s.Store.EndWaitingBuild(r.Context(), d.ID, models.StatusCancelled, "tempat build project diganti")
			}
		}
	}
	audID, _ := crypto.RandomHex(8)
	_ = s.Store.RecordAudit(r.Context(), &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: "project.build_mode", ResourceType: "project",
		ResourceID: id, MetadataJSON: fmt.Sprintf(`{"mode":%q}`, req.Mode), CreatedAt: time.Now().UTC(),
	})
	writeJSON(w, http.StatusOK, map[string]string{"build_mode": req.Mode})
}

// skipActions matches the commit messages for which GitHub does not run push
// workflows, so no build will come.
var skipActions = regexp.MustCompile(`(?i)\[(skip ci|ci skip|no ci|skip actions|actions skip)\]`)

// expectGitHubBuild handles a push to a project that is built on GitHub: the
// deployment waits for the workflow. When the pushed commit does not hold the
// workflow file it fails at once instead of waiting in vain.
func (s *Server) expectGitHubBuild(ctx context.Context, p *models.Project, deliveryID, sha, commitMessage string) (*models.Deployment, error) {
	dep, created, err := s.waitForGitHubBuild(ctx, p, sha, "github_webhook", deliveryID, commitMessage)
	if err != nil || !created {
		return dep, err
	}
	if _, err := s.readWorkflow(ctx, p, sha); !errors.Is(err, github.ErrNotFound) {
		return dep, nil
	}
	message := "Berkas " + workflowPath(p) + " belum ada di commit ini, jadi GitHub tidak membangunnya. Pasang dari Pengaturan build di panel."
	if ended, err := s.Store.EndWaitingBuild(ctx, dep.ID, models.StatusFailed, message); err == nil && ended {
		dep.Status, dep.ErrorMessage = models.StatusFailed, message
		s.deployLog(ctx, dep.ID, "error", message)
		s.notifyBuildFailed(ctx, p, dep.ID, message)
	}
	return dep, nil
}
