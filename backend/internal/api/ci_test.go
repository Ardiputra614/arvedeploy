package api

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/artifact"
	arvcrypto "github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

const ciSHA = "0123456789abcdef0123456789abcdef01234567"

// ciWorld is an API server with a project built on GitHub, plus a stand-in
// for GitHub that signs identity tokens and serves repository files.
type ciWorld struct {
	t      *testing.T
	st     *store.MemoryStore
	srv    *Server
	key    *rsa.PrivateKey
	claims map[string]any
	// workflow is what the repository holds; empty is a missing file.
	workflow string
	// Audiences of the tokens the runner asked for.
	mu        sync.Mutex
	audiences []string
	gh        *httptest.Server
}

func newCIWorld(t *testing.T) *ciWorld {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	c := &ciWorld{t: t, st: store.NewMemoryStore(), key: key, workflow: "x", claims: map[string]any{
		"repository": "acme/web", "ref": "refs/heads/main", "sha": ciSHA, "event_name": "push", "run_id": "77",
		"workflow_ref": "acme/web/.github/workflows/arvedeploy-web.yml@refs/heads/main",
	}}
	c.gh = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
				"kty": "RSA", "kid": "k", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
			}}})
		case r.URL.Path == "/token":
			if r.Header.Get("Authorization") != "bearer runner-token" || r.URL.Query().Get("api-version") != "2.0" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			aud := r.URL.Query().Get("audience")
			c.mu.Lock()
			c.audiences = append(c.audiences, aud)
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"value": c.token(aud)})
		case strings.HasSuffix(r.URL.Path, "/contents/.github/workflows/arvedeploy-web.yml") && c.workflow != "":
			_ = json.NewEncoder(w).Encode(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(c.workflow))})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(c.gh.Close)

	ctx := context.Background()
	if err := c.st.CreateProject(ctx, &models.Project{
		ID: "p1", Name: "Web", Slug: "web", RepoFullName: "Acme/web", Branch: "main",
		Preset: models.PresetReactStatic, OutputDir: "dist", Status: "configured",
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.st.SetProjectBuildMode(ctx, "p1", models.BuildModeGitHub); err != nil {
		t.Fatal(err)
	}
	if err := c.st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "u1", Role: models.RoleOwner, ScopeType: "global"}); err != nil {
		t.Fatal(err)
	}
	c.srv = newTestServer(t, c.st)
	c.srv.GitHubActions = &github.ActionsVerifier{JWKSURL: c.gh.URL + "/jwks"}
	c.srv.GitHub = github.New(c.gh.URL)
	helpers := t.TempDir()
	_, file, _, _ := runtime.Caller(0)
	real, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "..", "scripts", "arvedeploy-build"))
	if err != nil {
		t.Fatal(err)
	}
	c.srv.Cfg.BuildHelperBin = filepath.Join(helpers, "arvedeploy-build")
	for name, data := range map[string]string{
		"arvedeploy-build":     string(real),
		"arvedeploy-toolchain": "echo \"toolchain $*\"\n", // no downloads in tests
	} {
		if err := os.WriteFile(filepath.Join(helpers, name), []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (c *ciWorld) token(audience string) string {
	claims := map[string]any{"iss": github.ActionsIssuer, "aud": audience, "exp": time.Now().Add(5 * time.Minute).Unix(), "iat": time.Now().Unix()}
	for k, v := range c.claims {
		claims[k] = v
	}
	b, _ := json.Marshal(claims)
	in := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + base64.RawURLEncoding.EncodeToString(b)
	d := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, d[:])
	if err != nil {
		c.t.Fatal(err)
	}
	return in + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (c *ciWorld) post(path, token string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	c.srv.Router().ServeHTTP(rec, req)
	return rec
}

func (c *ciWorld) push(delivery, sha, message string) *httptest.ResponseRecorder {
	body := []byte(fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"head_commit":{"id":%q,"message":%q},"repository":{"full_name":"Acme/web"}}`, sha, sha, message))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", signWebhook("test-secret", body))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", delivery)
	rec := httptest.NewRecorder()
	c.srv.Router().ServeHTTP(rec, req)
	return rec
}

func (c *ciWorld) deployments() []models.Deployment {
	deps, err := c.st.ListDeployments(context.Background(), "p1")
	if err != nil {
		c.t.Fatal(err)
	}
	return deps
}

func (c *ciWorld) deployment(id string) models.Deployment {
	d, err := c.st.GetDeployment(context.Background(), id)
	if err != nil {
		c.t.Fatal(err)
	}
	return *d
}

func (c *ciWorld) setEnv(key, scope, value string) {
	enc, err := arvcrypto.EncryptAESGCM(c.srv.MasterKey, []byte(value))
	if err != nil {
		c.t.Fatal(err)
	}
	if err := c.st.UpsertEnvVar(context.Background(), &models.EnvVar{ID: key + scope, ProjectID: "p1", Key: key, Scope: scope, Ciphertext: enc}); err != nil {
		c.t.Fatal(err)
	}
}

func tarball(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "a.tgz")
	digest, err := artifact.PackageDirectory(dir, out, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	return data, digest
}

func TestCIRejectsOtherWorkflows(t *testing.T) {
	c := newCIWorld(t)
	const start = "/api/v1/ci/p1/start"
	if rec := c.post(start, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := c.post(start, c.token("arvedeploy:p2"), nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("token for another project: %d", rec.Code)
	}
	if rec := c.post("/api/v1/ci/nope/start", c.token("arvedeploy:nope"), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("unknown project: %d", rec.Code)
	}
	for name, change := range map[string][2]string{
		"repository":   {"repository", "evil/web"},
		"branch":       {"ref", "refs/heads/dev"},
		"pull request": {"event_name", "pull_request_target"},
		"workflow":     {"workflow_ref", "acme/web/.github/workflows/other.yml@refs/heads/main"},
	} {
		old := c.claims[change[0]]
		c.claims[change[0]] = change[1]
		rec := c.post(start, c.token("arvedeploy:p1"), nil)
		c.claims[change[0]] = old
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: got %d %s", name, rec.Code, rec.Body)
		}
	}
	_ = c.st.SetProjectBuildMode(context.Background(), "p1", models.BuildModeServer)
	if rec := c.post(start, c.token("arvedeploy:p1"), nil); rec.Code != http.StatusForbidden {
		t.Errorf("project built on the server accepted a GitHub build: %d", rec.Code)
	}
	if n := len(c.deployments()); n != 0 {
		t.Fatalf("rejected calls created %d deployments", n)
	}
}

func TestCIPushWaitsAndUploadDeploys(t *testing.T) {
	c := newCIWorld(t)
	ctx := context.Background()
	if rec := c.push("d1", ciSHA, "Judul"); rec.Code != http.StatusAccepted {
		t.Fatalf("push: %d %s", rec.Code, rec.Body)
	}
	deps := c.deployments()
	if len(deps) != 1 || deps[0].Status != models.StatusQueued || deps[0].Phase != models.PhaseGitHubBuild || deps[0].CommitMessage != "Judul" {
		t.Fatalf("push must wait for GitHub: %+v", deps)
	}
	if n, _, _ := c.st.CountPendingJobs(ctx, "p1"); n != 0 {
		t.Fatal("push must not start a build on the server")
	}
	id := deps[0].ID
	if rec := c.post("/api/v1/ci/p1/start", c.token("arvedeploy:p1"), nil); rec.Code != http.StatusOK || len(c.deployments()) != 1 {
		t.Fatalf("start must reuse the waiting deployment: %d %s", rec.Code, rec.Body)
	}

	data, digest := tarball(t, map[string]string{"index.html": "<html>gh</html>", "a/b.js": "1"})
	path := "/api/v1/ci/p1/artifact?deployment=" + id + "&sha256=" + digest
	// A token for the project alone, or for another file, cannot upload.
	for _, aud := range []string{"arvedeploy:p1", "arvedeploy:p1:sha256:" + strings.Repeat("0", 64)} {
		if rec := c.post(path, c.token(aud), data); rec.Code != http.StatusUnauthorized {
			t.Fatalf("audience %s: %d", aud, rec.Code)
		}
	}
	upload := func(files map[string]string) (*httptest.ResponseRecorder, string) {
		d, sum := tarball(t, files)
		return c.post("/api/v1/ci/p1/artifact?deployment="+id+"&sha256="+sum, c.token("arvedeploy:p1:sha256:"+sum), d), sum
	}
	if rec, _ := upload(map[string]string{"main.js": "1"}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("output without index.html: %d %s", rec.Code, rec.Body)
	}
	good := c.token("arvedeploy:p1:sha256:" + digest)
	if rec := c.post(path, good, append([]byte("x"), data...)); rec.Code != http.StatusBadRequest {
		t.Fatalf("changed file: %d", rec.Code)
	}
	c.claims["sha"] = strings.Repeat("a", 40)
	if rec := c.post(path, c.token("arvedeploy:p1:sha256:"+digest), data); rec.Code != http.StatusNotFound {
		t.Fatalf("run of another commit: %d", rec.Code)
	}
	c.claims["sha"] = ciSHA
	left, _ := os.ReadDir(filepath.Join(c.srv.Cfg.ReleasesDir, "p1", "staging"))
	if len(left) != 0 {
		t.Fatalf("rejected uploads left files: %v", left)
	}

	if rec := c.post(path, good, data); rec.Code != http.StatusAccepted {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	if rec := c.post(path, good, data); rec.Code != http.StatusAccepted {
		t.Fatalf("retried upload: %d", rec.Code)
	}
	if n, _, _ := c.st.CountPendingJobs(ctx, "p1"); n != 1 {
		t.Fatalf("jobs: %d", n)
	}
	d := c.deployment(id)
	if d.ArtifactDigest != digest || d.Phase != models.PhasePrepare || d.Status != models.StatusQueued {
		t.Fatalf("deployment: %+v", d)
	}
	staged := filepath.Join(c.srv.Cfg.ReleasesDir, "p1", "staging", ciSHA)
	if b, err := os.ReadFile(filepath.Join(staged, "unpacked", "index.html")); err != nil || string(b) != "<html>gh</html>" {
		t.Fatalf("staged: %q %v", b, err)
	}
	m, err := os.ReadFile(filepath.Join(staged, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := artifact.ParseAndValidateManifest(m, "p1"); err != nil {
		t.Fatal(err)
	}
}

func TestCIStoppedOrReplacedBuildIsRefused(t *testing.T) {
	c := newCIWorld(t)
	c.push("d1", ciSHA, "satu")
	first := c.deployments()[0].ID
	data, digest := tarball(t, map[string]string{"index.html": "x"})
	c.push("d2", strings.Repeat("b", 40), "dua")
	if d := c.deployment(first); d.Status != models.StatusSuperseded {
		t.Fatalf("older push: %+v", d)
	}
	rec := c.post("/api/v1/ci/p1/artifact?deployment="+first+"&sha256="+digest, c.token("arvedeploy:p1:sha256:"+digest), data)
	if rec.Code != http.StatusConflict {
		t.Fatalf("superseded build accepted: %d", rec.Code)
	}
	if n, _, _ := c.st.CountPendingJobs(context.Background(), "p1"); n != 0 {
		t.Fatal("a refused build was queued")
	}
}

func TestCILateWebhookAndSkippedPushes(t *testing.T) {
	c := newCIWorld(t)
	c.post("/api/v1/ci/p1/start", c.token("arvedeploy:p1"), nil)
	c.push("d1", ciSHA, "satu")
	if deps := c.deployments(); len(deps) != 1 || deps[0].TriggerType != triggerGitHubActions {
		t.Fatalf("webhook after start: %+v", deps)
	}
	c.push("d2", strings.Repeat("c", 40), "docs [skip ci]")
	if n := len(c.deployments()); n != 1 {
		t.Fatalf("[skip ci] opened a deployment: %d", n)
	}
	// Without the workflow file in the commit no build will come.
	if err := c.srv.Store.SaveGitHubConnection(context.Background(), &models.GitHubConnection{ID: "default", TokenCiphertext: func() []byte {
		b, _ := arvcrypto.EncryptAESGCM(c.srv.MasterKey, []byte("ghp_"+strings.Repeat("a", 30)))
		return b
	}()}); err != nil {
		t.Fatal(err)
	}
	c.workflow = ""
	c.push("d3", strings.Repeat("d", 40), "tanpa workflow")
	for _, d := range c.deployments() {
		if d.CommitSHA == strings.Repeat("d", 40) && (d.Status != models.StatusFailed || !strings.Contains(d.ErrorMessage, "arvedeploy-web.yml")) {
			t.Fatalf("missing workflow: %+v", d)
		}
	}
	// Auto deploy off: the push is ignored on both sides.
	_ = c.st.SetProjectAutoDeploy(context.Background(), "p1", false)
	before := len(c.deployments())
	c.push("d4", strings.Repeat("e", 40), "x")
	rec := c.post("/api/v1/ci/p1/start", c.token("arvedeploy:p1"), nil)
	if rec.Code != http.StatusOK || len(c.deployments()) != before {
		t.Fatalf("auto deploy off: %d, %d deployments", rec.Code, len(c.deployments()))
	}
}

func TestBuildModeEndpoint(t *testing.T) {
	c := newCIWorld(t)
	cookie, csrf := attachSession(t, c.srv, "u1")
	call := func(method, path, origin, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		c.srv.Router().ServeHTTP(rec, req)
		return rec
	}
	const mode = "/api/v1/projects/p1/build-mode"
	if rec := call("POST", mode, "http://1.2.3.4:15000", `{"mode":"github"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("plain http panel: %d", rec.Code)
	}
	if rec := call("POST", mode, "https://panel.example.com:15000", `{"mode":"github"}`); rec.Code != http.StatusOK {
		t.Fatalf("github: %d %s", rec.Code, rec.Body)
	}
	if rec := call("POST", "/api/v1/projects/p1/deployments", "", `{"commit_sha":"manual-trigger"}`); rec.Code != http.StatusConflict {
		t.Fatalf("manual deploy in GitHub mode: %d", rec.Code)
	}
	rec := call("GET", "/api/v1/projects/p1/github-build?origin=https://panel.example.com:15000", "", "")
	var v githubBuildView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(v.Content, `ARVEDEPLOY_URL: "https://panel.example.com:15000"`) || strings.Contains(v.Content, "@@") ||
		!strings.HasPrefix(v.InstallURL, "https://github.com/Acme/web/new/main?filename=.github") {
		t.Fatalf("workflow: %+v", v)
	}
	c.push("d1", ciSHA, "x")
	if rec := call("POST", mode, "", `{"mode":"server"}`); rec.Code != http.StatusOK {
		t.Fatalf("server: %d", rec.Code)
	}
	if d := c.deployments()[0]; d.Status != models.StatusCancelled {
		t.Fatalf("switching must end the wait: %+v", d)
	}
}

// TestCIRunnerScript runs the workflow's own shell step and the kit's run.sh
// against the API, with the real build helper, as a GitHub runner would.
func TestCIRunnerScript(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the build helper refuses direct builds as root")
	}
	for _, tool := range []string{"bash", "curl", "jq", "tar", "realpath"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	c := newCIWorld(t)
	c.setEnv("VITE_API", "runtime", "https://api.example/it's $HOME")
	c.setEnv("BUILD_KEY", "build", "sangat-rahasia")
	c.setEnv("DB_PASSWORD", "runtime", "never-leaves-the-server")
	api := httptest.NewServer(c.srv.Router())
	defer api.Close()

	_, script, ok := strings.Cut(renderWorkflow(&models.Project{ID: "p1", Slug: "web", Branch: "main"}, api.URL), "        run: |\n")
	if !ok {
		t.Fatal("workflow has no run step")
	}
	script = strings.ReplaceAll(script, "\n          ", "\n")

	repo := map[string]string{"package.json": `{"engines":{"node":">=18"}}`}
	run := func(npm string) (string, error) {
		tmp := t.TempDir()
		ws := filepath.Join(tmp, "work", "web", "web")
		bin := filepath.Join(tmp, "bin")
		for _, d := range []string{ws, bin, filepath.Join(tmp, "tc")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for name, data := range repo {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(ws, name)), 0o755)
			if err := os.WriteFile(filepath.Join(ws, name), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(npm), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", script)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(), "RUNNER_TEMP="+tmp, "GITHUB_WORKSPACE="+ws, "ARVEDEPLOY_URL="+api.URL, "ARVEDEPLOY_PROJECT=p1",
			"ACTIONS_ID_TOKEN_REQUEST_TOKEN=runner-token", "ACTIONS_ID_TOKEN_REQUEST_URL="+c.gh.URL+"/token?api-version=2.0",
			"ARVEDEPLOY_TOOLCHAIN_DIR="+filepath.Join(tmp, "tc"), "ARVEDEPLOY_NPM_BIN="+filepath.Join(bin, "npm"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	out, err := run(`#!/bin/sh
[ "$1" = run ] || exit 0
mkdir -p dist/assets
printf '%s|%s|%s' "$VITE_API" "$BUILD_KEY" "$DB_PASSWORD" > dist/index.html
echo asset > dist/assets/a.js
`)
	if err != nil {
		t.Fatalf("runner failed: %v\n%s", err, out)
	}
	deps := c.deployments()
	if len(deps) != 1 || deps[0].Phase != models.PhasePrepare {
		t.Fatalf("deployments: %+v\n%s", deps, out)
	}
	page, err := os.ReadFile(filepath.Join(c.srv.Cfg.ReleasesDir, "p1", "staging", ciSHA, "unpacked", "index.html"))
	if want := "https://api.example/it's $HOME|sangat-rahasia|"; err != nil || string(page) != want {
		t.Fatalf("build output %q (%v), want %q", page, err, want)
	}
	if !strings.Contains(out, "::add-mask::sangat-rahasia") || strings.Contains(out, "never-leaves") {
		t.Fatalf("log: %s", out)
	}
	sum := deps[0].ArtifactDigest
	if _, err := hex.DecodeString(sum); err != nil || c.audiences[len(c.audiences)-1] != "arvedeploy:p1:sha256:"+sum {
		t.Fatalf("upload token audience: %v", c.audiences)
	}

	// A Go server with its frontend.
	if goBin, err := exec.LookPath("go"); err == nil {
		p, _ := c.st.GetProject(context.Background(), "p1")
		p.Preset, p.BuildTarget, p.OutputDir = models.PresetGoBinary, "./cmd/web", "ui/dist"
		_ = c.st.UpdateProject(context.Background(), p)
		c.srv.Cfg.MaxArtifactBytes = 64 << 20
		c.claims["sha"] = strings.Repeat("9", 40)
		t.Setenv("ARVEDEPLOY_GO_BIN", goBin)
		repo = map[string]string{"go.mod": "module x\n\ngo 1.21\n", "cmd/web/main.go": "package main\nfunc main() { println(\"halo\") }\n", "ui/package.json": "{}"}
		out, err := run("#!/bin/sh\n[ \"$1\" = run ] || exit 0\nmkdir -p ui/dist dist; echo ui > dist/index.html; echo ui > ui/dist/index.html\n")
		if err != nil {
			t.Fatalf("go build: %v\n%s", err, out)
		}
		dir := filepath.Join(c.srv.Cfg.ReleasesDir, "p1", "staging", strings.Repeat("9", 40), "unpacked")
		if b, err := exec.Command(filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(b) != "halo\n" {
			t.Fatalf("binary: %q %v", b, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "public", "index.html")); err != nil {
			t.Fatal(err)
		}
	}

	// A build that fails is reported with its log, without secrets.
	c.claims["sha"] = strings.Repeat("f", 40)
	out, err = run("#!/bin/sh\n[ \"$1\" = run ] || exit 0\necho \"boom $BUILD_KEY\"; exit 7\n")
	if err == nil {
		t.Fatalf("a failed build must fail the workflow:\n%s", out)
	}
	for _, d := range c.deployments() {
		if d.CommitSHA != strings.Repeat("f", 40) {
			continue
		}
		if d.Status != models.StatusFailed || !strings.Contains(d.ErrorMessage, "/actions/runs/77") {
			t.Fatalf("failed build: %+v\n%s", d, out)
		}
		logs, _ := c.st.ListDeploymentLogs(context.Background(), d.ID, 0)
		all := ""
		for _, l := range logs {
			all += l.Message + "\n"
		}
		if !strings.Contains(all, "boom ***") || strings.Contains(all, "sangat-rahasia") {
			t.Fatalf("log: %s", all)
		}
		return
	}
	t.Fatal("no deployment for the failed build")
}
