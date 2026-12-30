package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/artifact"
	"github.com/arvedeploy/arvedeploy/internal/build"
	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/runtimever"
)

// The endpoints under /api/v1/ci/ are called by a project's GitHub Actions
// workflow. There is no shared key: every request carries an identity token
// that GitHub signs for that one workflow run. The token must be made out to
// this project ("arvedeploy:<project id>"), and for an upload also to the
// SHA-256 of the file, so it cannot be used for anything else.

//go:embed ci_run.sh
var ciRunScript []byte

const (
	triggerGitHubActions = "github_actions"
	ciMaxLogBytes        = 16 << 10
	ciTransferTimeout    = 10 * time.Minute
)

// ciAuthorize verifies the caller's GitHub identity token and returns the
// project it may act for. It answers the request itself on failure.
func (s *Server) ciAuthorize(w http.ResponseWriter, r *http.Request, audienceSuffix string) (*models.Project, *github.ActionsClaims, bool) {
	if !s.HookLimit.Allow(s.clientIP(r)) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return nil, nil, false
	}
	id := r.PathValue("id")
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || artifact.ValidateProjectID(id) != nil {
		writeError(w, http.StatusUnauthorized, "GitHub Actions identity token required")
		return nil, nil, false
	}
	claims, err := s.GitHubActions.Verify(r.Context(), strings.TrimSpace(token), "arvedeploy:"+id+audienceSuffix)
	if err != nil {
		if errors.Is(err, github.ErrActionsToken) {
			writeError(w, http.StatusUnauthorized, err.Error())
			return nil, nil, false
		}
		s.Logger.Error("cannot verify GitHub Actions token", "error", err)
		writeError(w, http.StatusBadGateway, "panel tidak bisa mengambil kunci tanda tangan GitHub; coba lagi")
		return nil, nil, false
	}
	// Any repository on GitHub can make a token with this audience, so say
	// nothing about the project until the repository matches.
	project, err := s.Store.GetProject(r.Context(), id)
	if err != nil || project.RepoFullName == "" || !strings.EqualFold(project.RepoFullName, claims.Repository) {
		writeError(w, http.StatusForbidden, "this repository may not deploy to this project")
		return nil, nil, false
	}
	reason := ""
	switch {
	case project.BuildMode != models.BuildModeGitHub:
		reason = "project ini memakai build di server; pilih GitHub di panel dulu, atau hapus workflow ini"
	case claims.EventName != "push" && claims.EventName != "workflow_dispatch":
		reason = "hanya push dan Run workflow yang boleh deploy"
	case claims.Ref != "refs/heads/"+project.Branch:
		reason = "hanya branch " + project.Branch + " yang boleh deploy"
	case !strings.HasPrefix(strings.ToLower(claims.WorkflowRef), strings.ToLower(project.RepoFullName+"/"+workflowPath(project)+"@")):
		reason = "hanya berkas " + workflowPath(project) + " yang boleh deploy"
	case !commitSHARegex.MatchString(claims.SHA):
		reason = "commit tidak valid"
	}
	if reason != "" {
		writeError(w, http.StatusForbidden, reason)
		return nil, nil, false
	}
	claims.SHA = strings.ToLower(claims.SHA)
	return project, claims, true
}

func runURL(project *models.Project, claims *github.ActionsClaims) string {
	return "https://github.com/" + project.RepoFullName + "/actions/runs/" + claims.RunID
}

func (s *Server) ciDiskOK(w http.ResponseWriter) bool {
	if s.Metrics == nil {
		return true
	}
	m, err := s.Metrics.Snapshot(s.Cfg.DataDir)
	if err == nil && m.FreeDiskBytes < s.Cfg.MinFreeDiskBytes {
		writeError(w, http.StatusInsufficientStorage, "disk server hampir penuh, jadi hasil build tidak diterima")
		return false
	}
	return true
}

// handleCIStart opens (or finds) the deployment for the workflow's commit and
// returns the build kit: the build helpers, the project's build settings and
// its build variables.
func (s *Server) handleCIStart(w http.ResponseWriter, r *http.Request) {
	project, claims, ok := s.ciAuthorize(w, r, "")
	if !ok {
		return
	}
	skip := ""
	switch {
	case project.Status == "archived" || project.Status == "paused":
		skip = "Project sedang dihentikan di ARVEDEPLOY, jadi tidak di-build."
	case !project.AutoDeploy && claims.EventName == "push":
		skip = "Deploy otomatis project ini mati di ARVEDEPLOY, jadi push tidak di-build. Jalankan lewat Run workflow."
	}
	if skip != "" {
		s.writeKit(w, map[string]string{"config.sh": "SKIP_REASON=" + shellQuote(skip) + "\n"})
		return
	}
	if !s.ciDiskOK(w) {
		return
	}
	helpers := map[string]string{
		"arvedeploy-build":     s.Cfg.BuildHelperBin,
		"arvedeploy-toolchain": filepath.Join(filepath.Dir(s.Cfg.BuildHelperBin), "arvedeploy-toolchain"),
	}
	files := map[string]string{}
	for name, path := range helpers {
		data, err := os.ReadFile(path)
		if err != nil {
			s.Logger.Error("build helper is not readable", "path", path, "error", err)
			writeError(w, http.StatusInternalServerError, "build helper tidak ada di server; jalankan sudo arvedeploy update")
			return
		}
		files[name] = string(data)
	}
	exports, secrets, err := s.buildEnv(r.Context(), project.ID)
	if err != nil {
		s.Logger.Error("load build variables failed", "project", project.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "variabel build tidak bisa dibaca")
		return
	}
	dep, _, err := s.waitForGitHubBuild(r.Context(), project, claims.SHA, triggerGitHubActions, "", "")
	if err != nil {
		s.Logger.Error("create deployment for GitHub build failed", "project", project.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to create deployment")
		return
	}
	s.deployLog(r.Context(), dep.ID, "info", "GitHub mulai build: "+runURL(project, claims))
	files["config.sh"] = strings.Join([]string{
		"DEPLOYMENT_ID=" + shellQuote(dep.ID),
		"PRESET=" + shellQuote(string(project.Preset)),
		"OUTPUT_DIR=" + shellQuote(project.OutputDir),
		"BUILD_TARGET=" + shellQuote(project.BuildTarget),
		fmt.Sprintf("MAX_BYTES=%d", s.Cfg.MaxArtifactBytes),
	}, "\n") + "\n"
	files["env.sh"] = exports
	files["mask.txt"] = strings.Join(secrets, "\n")
	s.writeKit(w, files)
}

// writeKit sends the files as a .tar.gz. run.sh is always included.
func (s *Server) writeKit(w http.ResponseWriter, files map[string]string) {
	files["run.sh"] = string(ciRunScript)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, n := range names {
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: int64(len(files[n])), Typeflag: tar.TypeReg})
		_, _ = io.WriteString(tw, files[n])
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to prepare the build kit")
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

// handleCIPlan chooses the toolchain versions from the version hints the
// workflow read from the checkout. The answer is one instruction per line:
// "tool <name> [version]", "runtime <version>" or "log <text>".
func (s *Server) handleCIPlan(w http.ResponseWriter, r *http.Request) {
	project, _, ok := s.ciAuthorize(w, r, "")
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	hints := runtimever.ParseHints(string(body))
	choice, lines, err := s.Versions.Resolve(r.Context(), project.Preset, project.OutputDir, runtimever.FromProject(project), hints)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	var out strings.Builder
	line := func(parts ...string) { out.WriteString(strings.TrimSpace(strings.Join(parts, " ")) + "\n") }
	for _, l := range lines {
		line("log", strings.ReplaceAll(l, "\n", " "))
	}
	needGo, needNode, needPHP := runtimever.Needs(project.Preset, project.OutputDir, hints)
	if needGo {
		line("tool", "go", choice.Go)
	}
	if needNode {
		line("tool", "node", choice.Node)
	}
	if needPHP {
		line("tool", "php", choice.PHP)
	}
	// The version the app needs on this server to run; none is the pinned one.
	version := map[string]string{"node": choice.Node, "php": choice.PHP}[runtimeTool(project.Preset)]
	if version != "" {
		line("runtime", version)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, out.String())
}

// runtimeTool is the toolchain an app of this preset runs with on the server.
func runtimeTool(preset models.RuntimePreset) string {
	switch preset {
	case models.PresetNextJSNode:
		return "node"
	case models.PresetLaravel, models.PresetWordPress:
		return "php"
	}
	return ""
}

// ciDeployment returns the deployment named in the request when it belongs to
// the caller's project and commit.
func (s *Server) ciDeployment(w http.ResponseWriter, r *http.Request, project *models.Project, claims *github.ActionsClaims) (*models.Deployment, bool) {
	dep, err := s.Store.GetDeployment(r.Context(), r.URL.Query().Get("deployment"))
	if err != nil || dep.ProjectID != project.ID || !strings.EqualFold(dep.CommitSHA, claims.SHA) {
		writeError(w, http.StatusNotFound, "deployment not found")
		return nil, false
	}
	return dep, true
}

const errBuildNotWanted = "deploy ini sudah tidak menunggu hasil build (dihentikan, diganti push yang lebih baru, atau terlalu lama)"

// drainOnReject reads the rest of the upload before an error is sent.
// Otherwise Go closes the connection on an unread body, nginx answers 502,
// and the workflow never shows why the build was refused.
type drainOnReject struct {
	http.ResponseWriter
	body io.Reader
}

func (d *drainOnReject) WriteHeader(status int) {
	if status >= 400 {
		_, _ = io.Copy(io.Discard, d.body)
	}
	d.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the connection's deadlines.
func (d *drainOnReject) Unwrap() http.ResponseWriter { return d.ResponseWriter }

// handleCIArtifact receives the finished build, checks it like any uploaded
// artifact, and queues the deployment that was waiting for it.
func (s *Server) handleCIArtifact(w http.ResponseWriter, r *http.Request) {
	w = &drainOnReject{ResponseWriter: w, body: io.LimitReader(r.Body, s.Cfg.MaxArtifactBytes)}
	digest := strings.ToLower(r.URL.Query().Get("sha256"))
	if !digestRegex.MatchString(digest) {
		writeError(w, http.StatusBadRequest, "sha256 must be a 64-character hex digest")
		return
	}
	project, claims, ok := s.ciAuthorize(w, r, ":sha256:"+digest)
	if !ok {
		return
	}
	dep, ok := s.ciDeployment(w, r, project, claims)
	if !ok {
		return
	}
	accepted := func() {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted", "deployment_id": dep.ID})
	}
	if dep.Status != models.StatusQueued || dep.Phase != models.PhaseGitHubBuild {
		if dep.ArtifactDigest == digest && dep.Status != models.StatusCancelled && dep.Status != models.StatusSuperseded {
			accepted() // a retry of an upload that already went through
			return
		}
		writeError(w, http.StatusConflict, errBuildNotWanted)
		return
	}
	if r.ContentLength > s.Cfg.MaxArtifactBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "hasil build melebihi batas panel")
		return
	}
	if !s.ciDiskOK(w) {
		return
	}
	// Large uploads outlast the server's normal timeouts.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(ciTransferTimeout))
	_ = rc.SetWriteDeadline(time.Now().Add(ciTransferTimeout))

	manifest := &artifact.Manifest{
		SchemaVersion:  1,
		ProjectID:      project.ID,
		CommitSHA:      claims.SHA,
		Preset:         project.Preset,
		Artifact:       "artifact.tar.gz",
		SHA256:         digest,
		CreatedAt:      time.Now().UTC().Format(time.RFC3339),
		Entrypoint:     build.Entrypoint(project.Preset),
		BuildSettings:  build.SettingsFingerprint(project),
		RuntimeTool:    runtimeTool(project.Preset),
		RuntimeVersion: r.URL.Query().Get("runtime"),
	}
	stagingRoot := filepath.Join(s.Cfg.ReleasesDir, project.ID, "staging")
	if err := os.MkdirAll(stagingRoot, 0o750); err != nil {
		writeError(w, http.StatusInternalServerError, "staging dir error")
		return
	}
	tmp, err := os.MkdirTemp(stagingRoot, ".github-")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "staging dir error")
		return
	}
	defer os.RemoveAll(tmp)
	if status, err := s.receiveCIArtifact(r.Body, tmp, project, manifest); err != nil {
		s.Logger.Warn("GitHub build rejected", "project", project.ID, "deployment", dep.ID, "error", err)
		writeError(w, status, err.Error())
		return
	}

	// From here on the deployment is ours; a stop or a newer push that came in
	// during the upload wins.
	claimed, err := s.Store.ClaimWaitingBuild(r.Context(), dep.ID, digest)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update deployment")
		return
	}
	if !claimed {
		writeError(w, http.StatusConflict, errBuildNotWanted)
		return
	}
	ctx := context.WithoutCancel(r.Context())
	final := filepath.Join(stagingRoot, claims.SHA)
	now := time.Now().UTC()
	err = os.RemoveAll(final)
	if err == nil {
		err = os.Rename(tmp, final)
	}
	if err == nil {
		s.deployLog(ctx, dep.ID, "info", "Hasil build diterima dari GitHub: "+runURL(project, claims))
		err = s.Store.EnqueueJob(ctx, &models.Job{
			ID: "job_" + strings.TrimPrefix(dep.ID, "dep_"), ProjectID: project.ID, DeploymentID: dep.ID,
			Status: "pending", MaxAttempts: 3, CreatedAt: now, UpdatedAt: now,
		})
	}
	if err != nil {
		s.Logger.Error("queue GitHub build failed", "project", project.ID, "error", err)
		dep.Status, dep.ErrorMessage, dep.FinishedAt = models.StatusFailed, "failed to enqueue deployment job", &now
		_ = s.Store.UpdateDeployment(ctx, dep)
		writeError(w, http.StatusInternalServerError, "failed to enqueue deployment job")
		return
	}
	if _, err := s.Store.SupersedeQueuedDeployments(ctx, project.ID, dep.ID); err != nil {
		s.Logger.Warn("could not supersede older queued deployments", "project", project.ID, "error", err)
	}
	s.auditCI(ctx, "artifact.upload", project.ID, claims, dep.ID)
	accepted()
}

// receiveCIArtifact stores, verifies and unpacks the upload in dir, next to
// its manifest. The archive itself is not kept.
func (s *Server) receiveCIArtifact(body io.Reader, dir string, project *models.Project, manifest *artifact.Manifest) (int, error) {
	data, err := json.Marshal(manifest)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if _, err := artifact.ParseAndValidateManifest(data, project.ID); err != nil {
		return http.StatusBadRequest, err
	}
	archive := filepath.Join(dir, "artifact.tar.gz")
	f, err := os.OpenFile(archive, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o640)
	if err != nil {
		return http.StatusInternalServerError, errors.New("failed to save artifact")
	}
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, hash), io.LimitReader(body, s.Cfg.MaxArtifactBytes+1))
	if err := errors.Join(copyErr, f.Close()); err != nil {
		return http.StatusBadRequest, errors.New("kiriman hasil build terputus")
	}
	if n > s.Cfg.MaxArtifactBytes {
		return http.StatusRequestEntityTooLarge, errors.New("hasil build melebihi batas panel")
	}
	if hex.EncodeToString(hash.Sum(nil)) != manifest.SHA256 {
		return http.StatusBadRequest, artifact.ErrDigestMismatch
	}
	unpacked := filepath.Join(dir, "unpacked")
	if err := artifact.SafeExtractTarGz(archive, unpacked, s.Cfg.MaxArtifactBytes); err != nil {
		return http.StatusUnprocessableEntity, err
	}
	if err := build.CheckOutput(project, unpacked); err != nil {
		return http.StatusUnprocessableEntity, err
	}
	if err := errors.Join(os.Remove(archive), os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0o640)); err != nil {
		return http.StatusInternalServerError, errors.New("failed to store artifact manifest")
	}
	// MkdirTemp made it 0700; other staging directories are 0750.
	return http.StatusOK, os.Chmod(dir, 0o750) //nolint:gosec // same as every staging directory
}

// handleCIFailed ends the waiting deployment when the build on GitHub failed,
// with the last lines of its log.
func (s *Server) handleCIFailed(w http.ResponseWriter, r *http.Request) {
	project, claims, ok := s.ciAuthorize(w, r, "")
	if !ok {
		return
	}
	dep, ok := s.ciDeployment(w, r, project, claims)
	if !ok {
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, ciMaxLogBytes))
	message := "Build di GitHub gagal. Log lengkap: " + runURL(project, claims)
	ended, err := s.Store.EndWaitingBuild(r.Context(), dep.ID, models.StatusFailed, message)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update deployment")
		return
	}
	if !ended {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
		return
	}
	text := strings.ReplaceAll(strings.ToValidUTF8(string(body), ""), "\x00", "")
	if _, secrets, err := s.buildEnv(r.Context(), project.ID); err == nil {
		for _, v := range secrets {
			text = strings.ReplaceAll(text, v, "***")
		}
	} else {
		text = "" // never risk showing a value that cannot be hidden
	}
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimRight(line, "\r "); line != "" {
			s.deployLog(r.Context(), dep.ID, "info", line)
		}
	}
	s.deployLog(r.Context(), dep.ID, "error", message)
	s.notifyBuildFailed(r.Context(), project, dep.ID, message)
	s.auditCI(r.Context(), "deployment.github_build_failed", project.ID, claims, dep.ID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "recorded"})
}

func (s *Server) notifyBuildFailed(ctx context.Context, project *models.Project, depID, message string) {
	_ = s.Store.AddNotification(ctx, &models.Notification{
		ID: "notif-" + depID, ProjectID: project.ID, Severity: "critical",
		Title: "Deployment failed for " + project.Name, Message: message, CreatedAt: time.Now().UTC(),
	})
}

func (s *Server) deployLog(ctx context.Context, depID, level, message string) {
	_ = s.Store.AppendDeploymentLog(ctx, &models.DeploymentLog{
		DeploymentID: depID, Level: level, Message: message, CreatedAt: time.Now().UTC(),
	})
}

func (s *Server) auditCI(ctx context.Context, action, projectID string, claims *github.ActionsClaims, depID string) {
	audID, _ := crypto.RandomHex(8)
	meta, _ := json.Marshal(map[string]string{"deployment_id": depID, "commit_sha": claims.SHA, "run_id": claims.RunID})
	_ = s.Store.RecordAudit(ctx, &models.AuditLog{
		ID: "aud_" + audID, ActorID: triggerGitHubActions, Action: action, ResourceType: "project",
		ResourceID: projectID, MetadataJSON: string(meta), CreatedAt: time.Now().UTC(),
	})
}

// waitForGitHubBuild returns the deployment that waits for GitHub to build
// commit sha, creating it when the push webhook or the workflow (whichever
// came first) has not yet. Older waiting deployments are superseded.
func (s *Server) waitForGitHubBuild(ctx context.Context, project *models.Project, sha, trigger, deliveryID, commitMessage string) (*models.Deployment, bool, error) {
	s.ciMu.Lock()
	defer s.ciMu.Unlock()
	sha = strings.ToLower(sha)
	deps, err := s.Store.ListDeployments(ctx, project.ID)
	if err != nil {
		return nil, false, err
	}
	now := time.Now().UTC()
	waiting := func(d *models.Deployment) bool {
		return d.Status == models.StatusQueued && d.Phase == models.PhaseGitHubBuild
	}
	for i := range deps {
		d := &deps[i]
		if !strings.EqualFold(d.CommitSHA, sha) {
			continue
		}
		// A webhook that arrives after its workflow already ran must not
		// start waiting for a second one.
		late := trigger != triggerGitHubActions && d.TriggerType == triggerGitHubActions && now.Sub(d.StartedAt) < 15*time.Minute
		if waiting(d) || late {
			return d, false, nil
		}
	}
	depID, err := crypto.RandomHex(8)
	if err != nil {
		return nil, false, err
	}
	dep := &models.Deployment{
		ID: "dep_" + depID, ProjectID: project.ID, CommitSHA: sha, Status: models.StatusQueued,
		Phase: models.PhaseGitHubBuild, TriggerType: trigger, DeliveryID: deliveryID,
		CommitMessage: commitMessage, StartedAt: now,
	}
	if err := s.Store.CreateDeployment(ctx, dep); err != nil {
		return nil, false, fmt.Errorf("create deployment: %w", err)
	}
	for i := range deps {
		if waiting(&deps[i]) {
			if _, err := s.Store.EndWaitingBuild(ctx, deps[i].ID, models.StatusSuperseded, "superseded by a newer push"); err != nil {
				s.Logger.Warn("could not supersede older waiting deployment", "project", project.ID, "error", err)
			}
		}
	}
	_ = s.Store.RecordAudit(ctx, &models.AuditLog{
		ID: "aud_" + depID, ActorID: trigger, Action: "deployment.trigger", ResourceType: "deployment",
		ResourceID: dep.ID, MetadataJSON: fmt.Sprintf(`{"commit_sha":%q}`, sha), CreatedAt: now,
	})
	s.deployLog(ctx, dep.ID, "info", "Menunggu GitHub Actions membangun commit "+sha)
	return dep, true, nil
}

// publicEnvPrefixes mark variables that frameworks put into the browser
// bundle, so they are needed while building and are public anyway.
var publicEnvPrefixes = []string{"NEXT_PUBLIC_", "NUXT_PUBLIC_", "PUBLIC_", "EXPO_PUBLIC_", "VITE_", "REACT_APP_", "VUE_APP_", "GATSBY_"}

func publicEnvKey(key string) bool {
	for _, p := range publicEnvPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// buildEnv returns the variables a build on GitHub gets, as shell export
// lines: those with scope build, and runtime ones that are public by name.
// Other runtime variables never leave the server. secrets are the values to
// hide from logs.
func (s *Server) buildEnv(ctx context.Context, projectID string) (exports string, secrets []string, err error) {
	vars, err := s.Store.ListEnvVars(ctx, projectID)
	if err != nil {
		return "", nil, err
	}
	// Runtime first, so a build value of the same name wins.
	sort.Slice(vars, func(i, j int) bool {
		if vars[i].Scope != vars[j].Scope {
			return vars[i].Scope == "runtime"
		}
		return vars[i].Key < vars[j].Key
	})
	var out strings.Builder
	for _, ev := range vars {
		public := publicEnvKey(ev.Key)
		if ev.Scope != "build" && !public {
			continue
		}
		if !envKeyRegex.MatchString(ev.Key) {
			continue
		}
		plain, err := crypto.DecryptAESGCM(s.MasterKey, ev.Ciphertext)
		if err != nil {
			return "", nil, fmt.Errorf("decrypt env var %s: %w", ev.Key, err)
		}
		out.WriteString("export " + ev.Key + "=" + shellQuote(string(plain)) + "\n")
		if public {
			continue
		}
		for _, line := range strings.Split(string(plain), "\n") {
			if line = strings.TrimSpace(line); len(line) >= 6 {
				secrets = append(secrets, line)
			}
		}
	}
	// Longest first, so a value inside another one cannot leave a rest.
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	return out.String(), secrets, nil
}

func shellQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}
