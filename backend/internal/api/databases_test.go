package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/dbinfo"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

func TestListDatabases(t *testing.T) {
	st := store.NewMemoryStore()
	ctx := context.Background()
	for _, p := range []models.Project{
		{ID: "proj_shop", Name: "Toko", Slug: "toko", Preset: models.PresetLaravel, Status: "active"},
		{ID: "proj_pos", Name: "Kasir", Slug: "kasir", Preset: models.PresetGoBinary, Status: "active"},
		{ID: "proj_empty", Name: "Kosong", Slug: "kosong", Preset: models.PresetGoBinary, Status: "active"},
		{ID: "proj_static", Name: "Statis", Slug: "statis", Preset: models.PresetReactStatic, Status: "active"},
	} {
		p := p
		if err := st.CreateProject(ctx, &p); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.AddMembership(ctx, &models.Membership{ID: "m1", UserID: "owner", Role: models.RoleOwner, ScopeType: "global"})
	_ = st.AddMembership(ctx, &models.Membership{ID: "m2", UserID: "admin", Role: models.RoleAdmin, ScopeType: "global"})
	srv := newTestServer(t, st)

	set := func(project, key, value, scope string) {
		ct, err := crypto.EncryptAESGCM(srv.MasterKey, []byte(value))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertEnvVar(ctx, &models.EnvVar{ID: project + key, ProjectID: project, Key: key, Scope: scope, Ciphertext: ct}); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{
		"DB_CONNECTION": "mysql", "DB_HOST": "127.0.0.1", "DB_PORT": "3306",
		"DB_DATABASE": "arv_shop", "DB_USERNAME": "arv_shop", "DB_PASSWORD": "rahasia-toko",
	} {
		set("proj_shop", k, v, "runtime")
	}
	set("proj_pos", "DB_DSN", "postgres://avnadmin:rahasia-kasir@pg-contoh.aivencloud.com:12345/kasir?sslmode=require", "runtime")
	set("proj_static", "DATABASE_URL", "postgres://a:b@127.0.0.1/c", "runtime")

	srv.InspectDB = func(_ context.Context, target dbinfo.Target) dbinfo.Result {
		if target.Name == "kasir" {
			return dbinfo.Result{Status: dbinfo.StatusUnreachable, SizeBytes: -1}
		}
		return dbinfo.Result{Status: dbinfo.StatusOK, SizeBytes: 2048}
	}

	get := func(user string) *httptest.ResponseRecorder {
		cookie, _ := attachSession(t, srv, user)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/databases", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	if rec := get("admin"); rec.Code != http.StatusForbidden {
		t.Fatalf("only the owner may list databases, admin got %d", rec.Code)
	}
	rec := get("owner")
	if rec.Code != http.StatusOK {
		t.Fatalf("owner got %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "rahasia") {
		t.Fatalf("passwords must never be returned: %s", rec.Body.String())
	}
	var body struct {
		Databases []databaseEntry `json:"databases"`
		Without   []string        `json:"without_database"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	byProject := map[string]databaseEntry{}
	for _, e := range body.Databases {
		byProject[e.ProjectName] = e
	}
	if len(body.Databases) != 2 || len(body.Without) != 1 || body.Without[0] != "Kosong" {
		t.Fatalf("unexpected list: %s", rec.Body.String())
	}
	shop := byProject["Toko"]
	if shop.Engine != "mariadb" || shop.Location != "server" || shop.Status != "ok" || shop.SizeBytes == nil || *shop.SizeBytes != 2048 {
		t.Fatalf("local database: %+v", shop)
	}
	pos := byProject["Kasir"]
	if pos.Engine != "postgres" || pos.Location != "external" || pos.Provider != "Aiven" || pos.Status != "unreachable" || pos.SizeBytes != nil {
		t.Fatalf("external database: %+v", pos)
	}
}
