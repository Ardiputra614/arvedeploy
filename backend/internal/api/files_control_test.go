package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/files"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// localFiles runs the file manager in-process against base (like the root
// helper does against /var/lib/arvedeploy/apps).
func localFiles(t *testing.T, base string) FilesRunner {
	return func(_ context.Context, in io.Reader, out io.Writer, args ...string) (int, string, error) {
		root, err := files.ForProject(base, args[1])
		if err != nil {
			return 3, err.Error(), nil
		}
		arg := func(i int) string {
			if i+2 < len(args) {
				return args[i+2]
			}
			return ""
		}
		switch args[0] {
		case "list":
			var l []files.Entry
			if l, err = root.List(arg(0)); err == nil {
				err = json.NewEncoder(out).Encode(l)
			}
		case "read":
			err = root.Read(arg(0), out)
		case "write":
			err = root.Write(arg(0), in, -1)
		case "mkdir":
			err = root.Mkdir(arg(0))
		case "delete":
			err = root.Delete(arg(0))
		case "rename":
			err = root.Rename(arg(0), arg(1))
		}
		switch {
		case err == nil:
			return 0, "", nil
		case err == files.ErrNotFound:
			return 2, err.Error(), nil
		case err == files.ErrInvalidPath:
			return 3, err.Error(), nil
		case err == files.ErrNoData:
			return 4, err.Error(), nil
		}
		return 1, err.Error(), nil
	}
}

func TestFileManagerEndpoints(t *testing.T) {
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "proj_abc123", Name: "WP", Slug: "wp", Preset: models.PresetWordPress, Status: "active"})
	_ = st.CreateProject(ctx, &models.Project{ID: "proj_static", Name: "S", Slug: "s", Preset: models.PresetReactStatic, Status: "active"})
	seedGitHubOwner(t, st, models.RoleOwner)
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, runtime.AppKey("proj_abc123")), 0o770); err != nil {
		t.Fatal(err)
	}
	srv.Files = localFiles(t, base)
	cookie, csrf := attachSession(t, srv, "u1")
	do := func(method, url string, body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, url, body)
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	if rec := do(http.MethodPost, "/api/v1/projects/proj_abc123/files/mkdir", strings.NewReader(`{"path":"uploads"}`)); rec.Code != 200 {
		t.Fatalf("mkdir: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPut, "/api/v1/projects/proj_abc123/files/content?path=uploads/a.txt", strings.NewReader("hello")); rec.Code != 200 {
		t.Fatalf("write: %d %s", rec.Code, rec.Body.String())
	}
	rec := do(http.MethodGet, "/api/v1/projects/proj_abc123/files?path=uploads", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"a.txt"`) || !strings.Contains(rec.Body.String(), `"path":"/uploads"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodGet, "/api/v1/projects/proj_abc123/files/content?path=uploads/a.txt&download=1", nil)
	if rec.Code != 200 || rec.Body.String() != "hello" || !strings.Contains(rec.Header().Get("Content-Disposition"), "a.txt") {
		t.Fatalf("read: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodPost, "/api/v1/projects/proj_abc123/files/rename", strings.NewReader(`{"from":"uploads/a.txt","to":"uploads/b.txt"}`)); rec.Code != 200 {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/v1/projects/proj_abc123/files/content?path=../../etc/passwd", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal: %d", rec.Code)
	}
	if rec := do(http.MethodDelete, "/api/v1/projects/proj_abc123/files?path=uploads", nil); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodGet, "/api/v1/projects/proj_abc123/files", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"entries":[]`) {
		t.Fatalf("empty list: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/v1/projects/proj_static/files", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("static project: %d", rec.Code)
	}
	// Without the CSRF token writes are refused.
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/proj_abc123/files/content?path=x", bytes.NewReader([]byte("x")))
	req.AddCookie(cookie)
	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("csrf: %d", rr.Code)
	}
}

func TestFileManagerRequiresUpdateRights(t *testing.T) {
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	_ = st.CreateProject(context.Background(), &models.Project{ID: "p1", Name: "WP", Slug: "wp", Preset: models.PresetWordPress, Status: "active"})
	seedGitHubOwner(t, st, models.RoleViewer)
	srv.Files = func(context.Context, io.Reader, io.Writer, ...string) (int, string, error) {
		t.Fatal("helper must not run")
		return 0, "", nil
	}
	cookie, _ := attachSession(t, srv, "u1")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/files", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer: %d", rec.Code)
	}
}

func TestProjectStopStartRestart(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	sw, releaseDir := seedNativeRollback(t, st, srv)
	_ = releaseDir
	// Make rel-2 the active release.
	if err := st.SetActiveRelease(ctx, "p1", "rel-2"); err != nil {
		t.Fatal(err)
	}
	cookie, csrf := attachSession(t, srv, "u1")
	post := func(action string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/"+action, nil)
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	if rec := post("stop"); rec.Code != 200 {
		t.Fatalf("stop: %d %s", rec.Code, rec.Body.String())
	}
	if p, _ := st.GetProject(ctx, "p1"); p.Status != "paused" {
		t.Fatalf("expected paused, got %s", p.Status)
	}
	sw.switched = false
	if rec := post("start"); rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	if p, _ := st.GetProject(ctx, "p1"); p.Status != "active" || !sw.switched {
		t.Fatalf("start did not activate: %s switched=%v", p.Status, sw.switched)
	}
	if rel, _ := st.GetActiveRelease(ctx, "p1"); rel.Port <= 0 {
		t.Fatal("expected a runtime port")
	}
	sw.switched = false
	if rec := post("restart"); rec.Code != 200 || !sw.switched {
		t.Fatalf("restart: %d %s", rec.Code, rec.Body.String())
	}
	audits, _ := st.ListAuditLogs(ctx, 20)
	seen := map[string]bool{}
	for _, a := range audits {
		seen[a.Action] = true
	}
	for _, a := range []string{"project.stop", "project.start", "project.restart"} {
		if !seen[a] {
			t.Fatalf("missing audit %s", a)
		}
	}
	_ = time.Now
}

func TestUpdateProjectBuildSettings(t *testing.T) {
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "p1", Name: "L", Slug: "l", Preset: models.PresetReactStatic, OutputDir: "dist", Status: "active", HealthCheckPath: "/"})
	seedGitHubOwner(t, st, models.RoleOwner)
	cookie, csrf := attachSession(t, srv, "u1")
	patch := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/v1/projects/p1", strings.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	if rec := patch(`{"preset":"go-binary","build_target":"./backend/cmd/server","output_dir":"frontend/dist","health_check_path":"/api/v1/health"}`); rec.Code != 200 {
		t.Fatalf("patch: %d %s", rec.Code, rec.Body.String())
	}
	p, _ := st.GetProject(ctx, "p1")
	if p.Preset != models.PresetGoBinary || p.BuildTarget != "./backend/cmd/server" || p.OutputDir != "frontend/dist" || p.HealthCheckPath != "/api/v1/health" {
		t.Fatalf("not saved: %+v", p)
	}
	if rec := patch(`{"output_dir":""}`); rec.Code != 200 {
		t.Fatalf("clear: %d", rec.Code)
	}
	if p, _ = st.GetProject(ctx, "p1"); p.OutputDir != "" || p.BuildTarget != "./backend/cmd/server" {
		t.Fatalf("clear output: %+v", p)
	}
	for _, bad := range []string{`{"preset":"docker"}`, `{"output_dir":"../x"}`, `{"health_check_path":"nope"}`} {
		if rec := patch(bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
}
