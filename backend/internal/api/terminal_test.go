package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// fakeTerminal runs a plain local shell in place of the sandboxed helper and
// records what the API asked for.
type fakeTerminal struct {
	mu       sync.Mutex
	specs    []runtime.TerminalSpec
	cleanups int
}

func (f *fakeTerminal) TerminalCommand(spec runtime.TerminalSpec) (*exec.Cmd, func(), error) {
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.mu.Unlock()
	cmd := exec.Command("/bin/sh")
	cmd.Dir = spec.ReleaseDir
	cmd.Env = append([]string{"PS1=$ ", "TERM=dumb", "PATH=/usr/bin:/bin"}, spec.Env...)
	return cmd, func() {
		f.mu.Lock()
		f.cleanups++
		f.mu.Unlock()
	}, nil
}

func (f *fakeTerminal) cleanupCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cleanups
}

type terminalFixture struct {
	srv  *Server
	st   *store.MemoryStore
	http *httptest.Server
	fake *fakeTerminal
	dir  string
}

func newTerminalFixture(t *testing.T) *terminalFixture {
	t.Helper()
	if _, err := exec.LookPath("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "Api", Slug: "api", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.CreateProject(ctx, &models.Project{ID: "p2", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "owner", Role: models.RoleOwner, ScopeType: "global"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m2", UserID: "admin", Role: models.RoleAdmin, ScopeType: "global"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m3", UserID: "powner", Role: models.RoleOwner, ScopeType: "project", ScopeID: "p1"})

	srv := newTestServer(t, st)
	dir := t.TempDir()
	_ = st.CreateRelease(ctx, &models.Release{ID: "rel-1", ProjectID: "p1", ArtifactPath: dir, Port: 31000, IsActive: true, CreatedAt: time.Now().UTC()})
	ct, err := crypto.EncryptAESGCM(srv.MasterKey, []byte("hello-from-env"))
	if err != nil {
		t.Fatal(err)
	}
	_ = st.UpsertEnvVar(ctx, &models.EnvVar{ID: "e1", ProjectID: "p1", Key: "GREETING", Scope: "runtime", Ciphertext: ct, UpdatedAt: time.Now().UTC()})

	fake := &fakeTerminal{}
	srv.Terminal = fake
	hs := httptest.NewServer(srv.Router())
	t.Cleanup(hs.Close)
	return &terminalFixture{srv: srv, st: st, http: hs, fake: fake, dir: dir}
}

func (f *terminalFixture) dial(t *testing.T, cookie *http.Cookie, project, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	url := "ws" + strings.TrimPrefix(f.http.URL, "http") + "/api/v1/projects/" + project + "/terminal"
	h := http.Header{}
	if cookie != nil {
		h.Set("Cookie", cookie.Name+"="+cookie.Value)
	}
	if origin != "" {
		h.Set("Origin", origin)
	}
	conn, resp, err := websocket.DefaultDialer.Dial(url, h)
	if conn != nil {
		t.Cleanup(func() { _ = conn.Close() })
	}
	return conn, resp, err
}

func (f *terminalFixture) origin() string { return f.http.URL }

// readUntil collects output until want appears or an exit/error message comes.
func readUntil(t *testing.T, conn *websocket.Conn, want string) (string, map[string]any) {
	t.Helper()
	var out strings.Builder
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		mt, data, err := conn.ReadMessage()
		if err != nil {
			return out.String(), nil
		}
		if mt == websocket.BinaryMessage {
			out.Write(data)
			if want != "" && strings.Contains(out.String(), want) {
				return out.String(), nil
			}
			continue
		}
		var msg map[string]any
		if json.Unmarshal(data, &msg) == nil && (msg["type"] == "exit" || msg["type"] == "error") {
			return out.String(), msg
		}
	}
	t.Fatalf("timed out waiting for %q; got %q", want, out.String())
	return "", nil
}

func send(t *testing.T, conn *websocket.Conn, text string) {
	t.Helper()
	if err := conn.WriteMessage(websocket.BinaryMessage, []byte(text)); err != nil {
		t.Fatal(err)
	}
}

func auditActions(t *testing.T, st *store.MemoryStore) []string {
	t.Helper()
	logs, err := st.ListAuditLogs(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range logs {
		out = append(out, l.Action)
	}
	return out
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition not met")
}

func TestOwnerOpensProjectTerminal(t *testing.T) {
	f := newTerminalFixture(t)
	cookie, _ := newSession(t, f.srv, "owner")
	conn, _, err := f.dial(t, cookie, "p1", f.origin())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	send(t, conn, "echo \"[$GREETING:$((40+2))]\"\n")
	readUntil(t, conn, "[hello-from-env:42]")

	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","cols":120,"rows":40}`)); err != nil {
		t.Fatal(err)
	}
	send(t, conn, "stty size; pwd\n")
	readUntil(t, conn, "40 120")

	send(t, conn, "exit 3\n")
	_, msg := readUntil(t, conn, "")
	if msg == nil || msg["reason"] != "exited" || msg["code"] != float64(3) {
		t.Fatalf("exit message = %v", msg)
	}

	f.fake.mu.Lock()
	spec := f.fake.specs[0]
	f.fake.mu.Unlock()
	if spec.ProjectID != "p1" || spec.ReleaseDir != f.dir || spec.Port != 31000 {
		t.Fatalf("spec = %+v", spec)
	}
	if len(spec.Env) != 1 || spec.Env[0] != "GREETING=hello-from-env" {
		t.Fatalf("env = %v", spec.Env)
	}
	waitFor(t, func() bool { return f.srv.terminals().Count() == 0 && f.fake.cleanupCount() == 1 })
	waitFor(t, func() bool {
		a := strings.Join(auditActions(t, f.st), ",")
		return strings.Contains(a, "terminal.open") && strings.Contains(a, "terminal.close")
	})
}

func TestTerminalOnlyForServerOwner(t *testing.T) {
	f := newTerminalFixture(t)
	for _, user := range []string{"admin", "powner"} {
		cookie, _ := newSession(t, f.srv, user)
		_, resp, err := f.dial(t, cookie, "p1", f.origin())
		if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: want 403, got err=%v resp=%v", user, err, resp)
		}
	}
	if _, resp, err := f.dial(t, nil, "p1", f.origin()); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous: want 401, got err=%v resp=%v", err, resp)
	}
	if len(f.fake.specs) != 0 {
		t.Fatal("a shell was prepared for a user who may not open one")
	}
}

func TestTerminalRejectsOtherOrigins(t *testing.T) {
	f := newTerminalFixture(t)
	cookie, _ := newSession(t, f.srv, "owner")
	for _, origin := range []string{"https://evil.example", ""} {
		_, resp, err := f.dial(t, cookie, "p1", origin)
		if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("origin %q: want 403, got err=%v resp=%v", origin, err, resp)
		}
	}
}

func TestTerminalRejectsStaticProjects(t *testing.T) {
	f := newTerminalFixture(t)
	cookie, _ := newSession(t, f.srv, "owner")
	_, resp, err := f.dial(t, cookie, "p2", f.origin())
	if err == nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("want 400, got err=%v resp=%v", err, resp)
	}
}

func TestLogoutClosesTerminal(t *testing.T) {
	f := newTerminalFixture(t)
	cookie, csrf := newSession(t, f.srv, "owner")
	conn, _, err := f.dial(t, cookie, "p1", f.origin())
	if err != nil {
		t.Fatal(err)
	}
	send(t, conn, "echo ready\n")
	readUntil(t, conn, "ready")

	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/v1/auth/logout", nil)
	req.AddCookie(cookie)
	req.Header.Set("X-CSRF-Token", csrf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	_, msg := readUntil(t, conn, "")
	if msg == nil || msg["reason"] != "logged_out" {
		t.Fatalf("exit message = %v", msg)
	}
	waitFor(t, func() bool { return f.srv.terminals().Count() == 0 && f.fake.cleanupCount() == 1 })
}

func TestIdleTerminalIsClosed(t *testing.T) {
	f := newTerminalFixture(t)
	f.srv.termLimits = &terminalLimits{idle: 300 * time.Millisecond, maxLife: time.Hour, tick: 50 * time.Millisecond}
	cookie, _ := newSession(t, f.srv, "owner")
	conn, _, err := f.dial(t, cookie, "p1", f.origin())
	if err != nil {
		t.Fatal(err)
	}
	_, msg := readUntil(t, conn, "")
	if msg == nil || msg["reason"] != "idle" {
		t.Fatalf("exit message = %v", msg)
	}
}

func TestTerminalLimitPerUser(t *testing.T) {
	f := newTerminalFixture(t)
	cookie, _ := newSession(t, f.srv, "owner")
	for i := 0; i < terminalPerUserLimit; i++ {
		conn, _, err := f.dial(t, cookie, "p1", f.origin())
		if err != nil {
			t.Fatal(err)
		}
		send(t, conn, "echo up\n")
		readUntil(t, conn, "up")
	}
	conn, _, err := f.dial(t, cookie, "p1", f.origin())
	if err != nil {
		t.Fatal(err)
	}
	_, msg := readUntil(t, conn, "")
	if msg == nil || msg["type"] != "error" || !strings.Contains(msg["message"].(string), "already have a terminal open") {
		t.Fatalf("message = %v", msg)
	}
}
