package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
	"github.com/arvedeploy/arvedeploy/internal/toolchain"
)

func TestProvisionDatabaseFlow(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "proj_ab12", Name: "Blog", Slug: "blog", Preset: models.PresetLaravel, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "owner", Role: models.RoleOwner, ScopeType: "global"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m2", UserID: "dev", Role: models.RoleDeveloper, ScopeType: "global"})
	srv := newTestServer(t, st)

	var mu sync.Mutex
	mariadbReady := false
	var calls []string
	installed := make(chan struct{}, 4)
	srv.Toolchains = &toolchain.Manager{
		Run: func(_ context.Context, args ...string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, strings.Join(args, " "))
			switch args[0] {
			case "status":
				if mariadbReady {
					return []byte(`[{"name":"mariadb","installed":true,"version":"MariaDB 10.11.8 (running)","state":"ready"}]`), nil
				}
				return []byte(`[{"name":"mariadb","installed":false,"state":"missing"}]`), nil
			case "install":
				return nil, nil
			case "create":
				return []byte("{\"host\":\"127.0.0.1\",\"port\":3306,\"database\":\"arv_ab12\",\"username\":\"arv_ab12\",\"password\":\"Secret123Secret123Secret123Secre\"}\n"), nil
			}
			return nil, nil
		},
		OnDone: func(string, error) { installed <- struct{}{} },
	}
	sessions := map[string][2]string{}
	for _, u := range []string{"owner", "dev"} {
		c, csrf := attachSession(t, srv, u)
		sessions[u] = [2]string{c.Value, csrf}
	}
	post := func(user string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/proj_ab12/database", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessions[user][0]})
		req.Header.Set("X-CSRF-Token", sessions[user][1])
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}

	if rec := post("dev"); rec.Code != http.StatusForbidden {
		t.Fatalf("developer must not create databases, got %d", rec.Code)
	}
	if rec := post("owner"); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Toolchain") {
		t.Fatalf("missing MariaDB must be refused (409), got %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	for _, c := range calls {
		if strings.HasPrefix(c, "install") || strings.HasPrefix(c, "create") {
			t.Fatalf("nothing may be installed or created while MariaDB is missing: %v", calls)
		}
	}
	mariadbReady = true
	mu.Unlock()
	select {
	case <-installed:
		t.Fatal("MariaDB install was started")
	default:
	}

	rec := post("owner")
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"database":"arv_ab12"`) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Secret123") {
		t.Fatal("the password must not be returned")
	}
	vars, _ := st.ListEnvVars(ctx, "proj_ab12")
	got := map[string]string{}
	for _, v := range vars {
		plain, err := crypto.DecryptAESGCM(srv.MasterKey, v.Ciphertext)
		if err != nil {
			t.Fatal(err)
		}
		got[v.Key] = string(plain)
		if v.Key == "DB_PASSWORD" && strings.Contains(v.MaskedVal, "Secret123") {
			t.Fatal("masked value leaks the password")
		}
	}
	want := map[string]string{"DB_CONNECTION": "mysql", "DB_HOST": "127.0.0.1", "DB_PORT": "3306",
		"DB_DATABASE": "arv_ab12", "DB_USERNAME": "arv_ab12", "DB_PASSWORD": "Secret123Secret123Secret123Secre"}
	if _, ok := got["ARVEDEPLOY_DATABASE"]; ok {
		t.Error("reserved ARVEDEPLOY_ variables must not be stored (the runtime refuses them)")
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}

	mu.Lock()
	before := len(calls)
	mu.Unlock()
	if rec := post("owner"); rec.Code != http.StatusOK {
		t.Fatalf("second call must report the existing database, got %d", rec.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, c := range calls[before:] {
		if strings.HasPrefix(c, "create") {
			t.Fatal("second call must not reset the password")
		}
	}
}

// newPostgresDBServer returns a server whose database helper is faked; call
// posts body to a project's database endpoint, or reads it when body is "GET".
func newPostgresDBServer(t *testing.T) (*Server, *store.MemoryStore, *[]string, func(project, body string) *httptest.ResponseRecorder) {
	t.Helper()
	st := store.NewMemoryStore()
	ctx := context.Background()
	_ = st.CreateProject(ctx, &models.Project{ID: "proj_ab12", Name: "Api", Slug: "api", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.CreateProject(ctx, &models.Project{ID: "proj_cd34", Name: "Web", Slug: "web", Preset: models.PresetGoBinary, Status: "active"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "owner", Role: models.RoleOwner, ScopeType: "global"})
	srv := newTestServer(t, st)
	srv.Cfg.DatabaseDSN = "postgres://arvedeploy@127.0.0.1/arvedeploy"
	var mu sync.Mutex
	calls := []string{}
	srv.Toolchains = &toolchain.Manager{Run: func(_ context.Context, args ...string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, strings.Join(args, " "))
		switch args[0] {
		case "status":
			return []byte(`[{"name":"mariadb","installed":false,"state":"missing"}]`), nil
		case "pg-create":
			name := "arv_" + strings.ReplaceAll(args[1], "-", "_")
			return []byte(`{"host":"127.0.0.1","port":5432,"database":"` + name + `","username":"` + name + `","password":"PgSecretPgSecretPgSecretPgSecret"}` + "\n"), nil
		}
		return nil, nil
	}}
	cookie, csrf := attachSession(t, srv, "owner")
	call := func(project, body string) *httptest.ResponseRecorder {
		method := http.MethodPost
		if body == "GET" {
			method, body = http.MethodGet, ""
		}
		req := httptest.NewRequest(method, "/api/v1/projects/"+project+"/database", strings.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	return srv, st, &calls, call
}

func envValue(t *testing.T, srv *Server, st *store.MemoryStore, project, key string) string {
	t.Helper()
	vars, _ := st.ListEnvVars(context.Background(), project)
	for _, v := range vars {
		if v.Key == key {
			plain, err := crypto.DecryptAESGCM(srv.MasterKey, v.Ciphertext)
			if err != nil {
				t.Fatal(err)
			}
			return string(plain)
		}
	}
	return ""
}

func TestProvisionPostgresDatabase(t *testing.T) {
	srv, st, calls, call := newPostgresDBServer(t)

	rec := call("proj_ab12", "GET")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"postgres":{"created":false,"database_url_taken":false,"server":"ready"}`) ||
		!strings.Contains(rec.Body.String(), `"server":"missing"`) {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	if len(*calls) != 1 || (*calls)[0] != "status" {
		t.Fatalf("reading the status must not create anything: %v", *calls)
	}
	if rec := call("proj_ab12", `{"engine":"oracle"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown engine = %d", rec.Code)
	}

	rec = call("proj_ab12", `{"engine":"postgres"}`)
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "PgSecret") {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	want := "postgres://arv_ab12:PgSecretPgSecretPgSecretPgSecret@127.0.0.1:5432/arv_ab12?sslmode=disable"
	if got := envValue(t, srv, st, "proj_ab12", "DATABASE_URL"); got != want {
		t.Fatalf("DATABASE_URL = %q", got)
	}
	if got := envValue(t, srv, st, "proj_ab12", "DB_DATABASE"); got != "" {
		t.Fatalf("PostgreSQL must not write DB_* variables, DB_DATABASE = %q", got)
	}
	if rec := call("proj_ab12", "GET"); !strings.Contains(rec.Body.String(), `"postgres":{"created":true`) {
		t.Fatalf("status after create = %s", rec.Body.String())
	}
	n := len(*calls)
	if rec := call("proj_ab12", `{"engine":"postgresql"}`); rec.Code != http.StatusOK {
		t.Fatalf("second create = %d", rec.Code)
	}
	for _, c := range (*calls)[n:] {
		if strings.HasPrefix(c, "pg-create") {
			t.Fatal("second call must not reset the password")
		}
	}
	logs, _ := st.ListAuditLogs(context.Background(), 5)
	if len(logs) == 0 || logs[0].Action != "database.create" || !strings.Contains(logs[0].MetadataJSON, `"engine":"postgres"`) {
		t.Fatalf("audit = %+v", logs)
	}
}

func TestProvisionPostgresKeepsUsersDatabaseURL(t *testing.T) {
	srv, st, calls, call := newPostgresDBServer(t)
	mine := "postgres://me:pw@db.example.com:5432/shop"
	ct, _ := crypto.EncryptAESGCM(srv.MasterKey, []byte(mine))
	_ = st.UpsertEnvVar(context.Background(), &models.EnvVar{ID: "e1", ProjectID: "proj_cd34", Key: "DATABASE_URL", Scope: "runtime", Ciphertext: ct, UpdatedAt: time.Now().UTC()})

	if rec := call("proj_cd34", "GET"); !strings.Contains(rec.Body.String(), `"database_url_taken":true`) {
		t.Fatalf("status = %s", rec.Body.String())
	}
	rec := call("proj_cd34", `{"engine":"postgres"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "DATABASE_URL") {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range *calls {
		if strings.HasPrefix(c, "pg-create") {
			t.Fatal("no database may be created when DATABASE_URL is taken")
		}
	}
	if got := envValue(t, srv, st, "proj_cd34", "DATABASE_URL"); got != mine {
		t.Fatalf("DATABASE_URL overwritten: %q", got)
	}
	// Another project's database URL is not mistaken for this one's.
	other := "postgres://arv_ab12:x@127.0.0.1:5432/arv_ab12?sslmode=disable"
	ct, _ = crypto.EncryptAESGCM(srv.MasterKey, []byte(other))
	_ = st.UpsertEnvVar(context.Background(), &models.EnvVar{ID: "e1", ProjectID: "proj_cd34", Key: "DATABASE_URL", Scope: "runtime", Ciphertext: ct, UpdatedAt: time.Now().UTC()})
	if ok, _ := srv.projectPostgresProvisioned(context.Background(), "proj_cd34"); ok {
		t.Fatal("a URL for another project's database counts as this project's")
	}
}

func TestProvisionPostgresServerDown(t *testing.T) {
	srv, _, _, call := newPostgresDBServer(t)
	srv.Toolchains = &toolchain.Manager{Run: func(context.Context, ...string) ([]byte, error) {
		return []byte("arvedeploy-db: PostgreSQL is not running (systemctl start postgresql)"), errors.New("exit 1")
	}}
	if rec := call("proj_ab12", `{"engine":"postgres"}`); rec.Code != http.StatusConflict {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
}
