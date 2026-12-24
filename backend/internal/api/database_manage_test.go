package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/dbinfo"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
	"github.com/arvedeploy/arvedeploy/internal/toolchain"
)

const outsideDSN = "postgres://avnadmin:s3cret@pg-x.aivencloud.com:20000/defaultdb?sslmode=require"

// fakePG stands in for the PostgreSQL programs. rows holds the row count of
// the one table of each database, by host.
type fakePG struct {
	rows      map[string]int64
	calls     []string
	copyErr   error
	answerErr []error
	lostRows  int64
}

func (f *fakePG) ops() *dbOps {
	note := func(s string) { f.calls = append(f.calls, s) }
	return &dbOps{
		pick:        func(int) (int, bool) { return 18, true },
		serverMajor: func(context.Context, dbinfo.Target) (int, error) { return 18, nil },
		dump: func(_ context.Context, _ int, t dbinfo.Target, path string) error {
			note("dump " + t.Host)
			return os.WriteFile(path, []byte("dump"), 0o600)
		},
		restore: func(_ context.Context, _ int, t dbinfo.Target, _ string) error {
			note("restore " + t.Host)
			return nil
		},
		copy: func(_ context.Context, _ int, src, dst dbinfo.Target) error {
			note("copy " + src.Host + " " + dst.Host)
			if f.copyErr == nil {
				f.rows[dst.Host] = f.rows[src.Host] - f.lostRows
			}
			return f.copyErr
		},
		rowCounts: func(_ context.Context, t dbinfo.Target) (map[string]int64, error) {
			if n, ok := f.rows[t.Host]; ok {
				return map[string]int64{"t": n}, nil
			}
			return map[string]int64{}, nil
		},
		empty: func(_ context.Context, t dbinfo.Target) error {
			note("empty " + t.Host)
			delete(f.rows, t.Host)
			return nil
		},
		answers: func(context.Context, int, string) error {
			if len(f.answerErr) == 0 {
				return nil
			}
			err := f.answerErr[0]
			f.answerErr = f.answerErr[1:]
			return err
		},
	}
}

type dbFixture struct {
	t     *testing.T
	srv   *Server
	st    *store.MemoryStore
	pg    *fakePG
	calls *[]string
	do    func(user, method, path, body string) *httptest.ResponseRecorder
}

func newDBFixture(t *testing.T) *dbFixture {
	t.Helper()
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	seedNativeRollback(t, st, srv)
	ctx := context.Background()
	if err := st.SetActiveRelease(ctx, "p1", "rel-2"); err != nil {
		t.Fatal(err)
	}
	_ = st.AddMembership(ctx, &models.Membership{ID: "m2", UserID: "adm", Role: models.RoleAdmin, ScopeType: "global"})
	pg := &fakePG{rows: map[string]int64{"pg-x.aivencloud.com": 7}}
	srv.pg = pg.ops()
	calls := []string{}
	n := 0
	srv.Toolchains = &toolchain.Manager{Run: func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "pg-create" || args[0] == "pg-drop" {
			n++
			name := "arv_" + strings.ReplaceAll(args[1], "-", "_")
			return []byte(`{"host":"127.0.0.1","port":5432,"database":"` + name + `","username":"` + name +
				`","password":"LocalPw` + strconv.Itoa(n) + `"}`), nil
		}
		return []byte("[]"), nil
	}}
	f := &dbFixture{t: t, srv: srv, st: st, pg: pg, calls: &calls}
	cookies, tokens := map[string]*http.Cookie{}, map[string]string{}
	f.do = func(user, method, path, body string) *httptest.ResponseRecorder {
		if cookies[user] == nil {
			cookies[user], tokens[user] = attachSession(t, srv, user)
		}
		cookie, csrf := cookies[user], tokens[user]
		req := httptest.NewRequest(method, "/api/v1/projects/p1"+path, strings.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	return f
}

func (f *dbFixture) set(key, scope, value string) {
	f.t.Helper()
	if err := f.srv.setEnv(context.Background(), "p1", envEntry{Key: key, Scope: scope, Value: value}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *dbFixture) env() map[string]string {
	f.t.Helper()
	list, err := f.srv.projectEnv(context.Background(), "p1")
	if err != nil {
		f.t.Fatal(err)
	}
	out := map[string]string{}
	for _, v := range list {
		out[v.Scope+" "+v.Key] = v.Value
	}
	return out
}

// job starts a job as the owner and waits for its end.
func (f *dbFixture) job(path, body string) dbJob {
	f.t.Helper()
	rec := f.do("u1", http.MethodPost, "/database/"+path, body)
	if rec.Code != http.StatusAccepted {
		f.t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
	}
	f.srv.dbJobWait.Wait()
	f.srv.dbJobMu.Lock()
	defer f.srv.dbJobMu.Unlock()
	return *f.srv.dbJobs["p1"]
}

func (f *dbFixture) running() bool {
	p, _ := f.st.GetProject(context.Background(), "p1")
	// The dry-run runtime starts no process; it records one and its stop.
	state, err := f.srv.Runtime.LoadProcessState("p1", "rel-2")
	return p.Status == "active" && err == nil && state.StoppedAt == nil
}

func TestDatabaseManageIsOwnerOnly(t *testing.T) {
	f := newDBFixture(t)
	for _, c := range [][2]string{{"GET", "/database/manage"}, {"POST", "/database/backup"}, {"POST", "/database/restore"},
		{"POST", "/database/password"}, {"POST", "/database/move"}, {"POST", "/database/move/undo"},
		{"GET", "/database/backups/20260101T000000Z-lokal.dump"}, {"DELETE", "/database/backups/20260101T000000Z-lokal.dump"}} {
		if rec := f.do("adm", c[0], c[1], ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s by an admin = %d", c[0], c[1], rec.Code)
		}
	}
}

func TestDatabaseMoveAndUndo(t *testing.T) {
	f := newDBFixture(t)
	f.set("DB_CONNECTION", "runtime", "postgres")
	f.set("DB_DSN", "runtime", outsideDSN)
	f.set("DB_DSN", "build", outsideDSN)
	f.set("OTHER", "runtime", "x")

	rec := f.do("u1", http.MethodGet, "/database/manage", "")
	if !strings.Contains(rec.Body.String(), `"provider":"Aiven"`) || strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatalf("manage = %s", rec.Body.String())
	}
	job := f.job("move", "")
	if job.State != "done" || !strings.Contains(job.Message, "7 baris") {
		t.Fatalf("job = %+v", job)
	}
	env := f.env()
	want := "postgres://arv_p1:LocalPw1@127.0.0.1:5432/arv_p1?sslmode=disable"
	if env["runtime DB_DSN"] != want || env["build DB_DSN"] != want || env["runtime OTHER"] != "x" || env["runtime DB_CONNECTION"] != "postgres" {
		t.Fatalf("env = %v", env)
	}
	if !f.running() {
		t.Fatal("the app must run after the move")
	}
	if rec := f.do("u1", http.MethodGet, "/database/manage", ""); !strings.Contains(rec.Body.String(), `"from":"pg-x.aivencloud.com"`) ||
		!strings.Contains(rec.Body.String(), `"local":true`) || strings.Contains(rec.Body.String(), "LocalPw") {
		t.Fatalf("manage after move = %s", rec.Body.String())
	}
	if ok, _ := f.srv.projectPostgresProvisioned(context.Background(), "p1"); !ok {
		t.Fatal("a moved database must count as this project's, so deleting the project can drop it")
	}

	if job := f.job("move/undo", ""); job.State != "done" {
		t.Fatalf("undo = %+v", job)
	}
	if env := f.env(); env["runtime DB_DSN"] != outsideDSN || env["build DB_DSN"] != outsideDSN || !f.running() {
		t.Fatalf("env after undo = %v", env)
	}
	if rec := f.do("u1", http.MethodPost, "/database/move/undo", ""); rec.Code != http.StatusConflict {
		t.Fatalf("second undo = %d", rec.Code)
	}

	// The local database still holds the earlier copy (and whatever was
	// written since): only "replace" overwrites it, after a backup.
	f.pg.rows["127.0.0.1"] = 9
	if job := f.job("move", ""); job.State != "failed" || !strings.Contains(job.Message, "Timpa") {
		t.Fatalf("move onto data = %+v", job)
	}
	f.pg.calls = nil
	if job := f.job("move", `{"replace":true}`); job.State != "done" {
		t.Fatalf("replace = %+v", job)
	}
	if want := []string{"dump 127.0.0.1", "empty 127.0.0.1", "copy pg-x.aivencloud.com 127.0.0.1"}; !slices.Equal(f.pg.calls, want) {
		t.Fatalf("calls = %v", f.pg.calls)
	}
}

func TestDatabaseJobsWaitForDeploys(t *testing.T) {
	f := newDBFixture(t)
	f.set("DATABASE_URL", "runtime", outsideDSN)
	if err := f.st.CreateDeployment(context.Background(), &models.Deployment{ID: "dep-q", ProjectID: "p1",
		Status: models.StatusQueued, StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if job := f.job("move", ""); job.State != "failed" || !strings.Contains(job.Message, "deploy") || len(f.pg.calls) != 0 {
		t.Fatalf("job = %+v calls = %v", job, f.pg.calls)
	}
}

func TestDatabaseMoveDBVariables(t *testing.T) {
	f := newDBFixture(t)
	for k, v := range map[string]string{"DB_CONNECTION": "pgsql", "DB_HOST": "db.example.com", "DB_DATABASE": "shop",
		"DB_USERNAME": "shop", "DB_PASSWORD": "pw", "DB_SSLMODE": "verify-full"} {
		f.set(k, "runtime", v)
	}
	f.pg.rows = map[string]int64{"db.example.com": 1}
	if job := f.job("move", ""); job.State != "done" {
		t.Fatalf("job = %+v", job)
	}
	env := f.env()
	for k, v := range map[string]string{"DB_HOST": "127.0.0.1", "DB_DATABASE": "arv_p1", "DB_USERNAME": "arv_p1",
		"DB_PASSWORD": "LocalPw1", "DB_SSLMODE": "disable", "DB_CONNECTION": "pgsql"} {
		if env["runtime "+k] != v {
			t.Errorf("%s = %q, want %q", k, env["runtime "+k], v)
		}
	}
	if _, ok := env["runtime DB_PORT"]; ok {
		t.Error("the default port needs no variable")
	}
}

func TestDatabaseMoveFailuresKeepTheOutsideDatabase(t *testing.T) {
	for name, break_ := range map[string]func(*fakePG){
		"copy fails":          func(p *fakePG) { p.copyErr = errors.New("psql: boom") },
		"rows differ":         func(p *fakePG) { p.lostRows = 1 },
		"app does not answer": func(p *fakePG) { p.answerErr = []error{errors.New("500")} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newDBFixture(t)
			f.set("DATABASE_URL", "runtime", outsideDSN)
			break_(f.pg)
			job := f.job("move", "")
			if job.State != "failed" || !strings.Contains(job.Message, "tetap memakai database lama") {
				t.Fatalf("job = %+v", job)
			}
			if env := f.env(); env["runtime DATABASE_URL"] != outsideDSN {
				t.Fatalf("env = %v", env)
			}
			if !f.running() {
				t.Fatal("the app must run again")
			}
			if _, ok := f.pg.rows["127.0.0.1"]; ok {
				t.Fatal("the copy must be cleared, so a retry starts clean")
			}
			if _, err := f.srv.readMove("p1"); err == nil {
				t.Fatal("no move to undo after a failure")
			}
		})
	}
}

func TestDatabasePasswordBackupRestore(t *testing.T) {
	f := newDBFixture(t)
	if job := f.job("backup", ""); job.State != "failed" {
		t.Fatalf("backup without a database = %+v", job)
	}
	local := "postgres://arv_p1:OldPassword@127.0.0.1:5432/arv_p1?sslmode=disable"
	f.set("DATABASE_URL", "runtime", local)
	f.set("DB_DSN", "build", local)

	if job := f.job("password", ""); job.State != "done" {
		t.Fatalf("password = %+v", job)
	}
	env := f.env()
	if !strings.Contains(env["runtime DATABASE_URL"], ":LocalPw1@") || !strings.Contains(env["build DB_DSN"], ":LocalPw1@") || !f.running() {
		t.Fatalf("env = %v", env)
	}

	if job := f.job("backup", ""); job.State != "done" {
		t.Fatalf("backup = %+v", job)
	}
	list, _ := f.srv.listBackups("p1")
	if len(list) != 1 || list[0].Kind != backupLocal {
		t.Fatalf("backups = %+v", list)
	}
	file := list[0].File
	for _, body := range []string{`{"file":"../../x"}`, `{"file":"20260101T000000Z-luar.dump"}`, `{"file":"20260101T000000Z-lokal.dump"}`} {
		if rec := f.do("u1", http.MethodPost, "/database/restore", body); rec.Code == http.StatusAccepted {
			t.Fatalf("restore %s was accepted", body)
		}
	}
	time.Sleep(5 * time.Millisecond) // file names carry milliseconds
	f.pg.calls = nil
	if job := f.job("restore", `{"file":"`+file+`"}`); job.State != "done" {
		t.Fatalf("restore = %+v", job)
	}
	if want := []string{"dump 127.0.0.1", "restore 127.0.0.1"}; !slices.Equal(f.pg.calls, want) || !f.running() {
		t.Fatalf("calls = %v", f.pg.calls)
	}

	rec := f.do("u1", http.MethodGet, "/database/backups/"+file, "")
	if rec.Code != http.StatusOK || rec.Body.String() != "dump" || !strings.Contains(rec.Header().Get("Content-Disposition"), file) {
		t.Fatalf("download = %d %q", rec.Code, rec.Body.String())
	}
	if rec := f.do("u1", http.MethodDelete, "/database/backups/"+file, ""); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d", rec.Code)
	}

	// Only the newest dbBackupsKept stay.
	for i := 0; i < dbBackupsKept+2; i++ {
		time.Sleep(3 * time.Millisecond)
		f.job("backup", "")
	}
	if list, _ := f.srv.listBackups("p1"); len(list) != dbBackupsKept {
		t.Fatalf("kept %d backups", len(list))
	}
}
