package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/github"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

func TestParseEnvFile(t *testing.T) {
	got := ParseEnvFile("# ARVE Leadgen\n\n# Wajib\nAPP_URL=https://x.example\nDATABASE_URL=postgres://U:P@H/D?sslmode=require\nexport PORT_X=8090 # comment\n" +
		"MAIL_FROM=\"ARVE <a@b.c>\"\nBAD LINE\n1BAD=x\nARVEDEPLOY_X=1\nAPP_URL=dup\nEMPTY=\r\n")
	want := []EnvTemplateVar{
		{"APP_URL", "https://x.example", "Wajib"},
		{"DATABASE_URL", "postgres://U:P@H/D?sslmode=require", ""},
		{"PORT_X", "8090", ""},
		{"MAIL_FROM", "ARVE <a@b.c>", ""},
		{"EMPTY", "", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%d: got %+v want %+v", i, got[i], want[i])
		}
	}
}

func TestEnvTemplateEndpoint(t *testing.T) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/leadgen/contents/backend/.env.example" && r.URL.Query().Get("ref") == "main" {
			_ = json.NewEncoder(w).Encode(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte("# Wajib\nDATABASE_URL=postgres://u:p@h/d\nAPP_URL=\n"))})
			return
		}
		w.WriteHeader(404)
	}))
	defer gh.Close()
	st := store.NewMemoryStore()
	srv := newTestServer(t, st)
	srv.GitHub = github.New(gh.URL)
	_ = st.CreateProject(context.Background(), &models.Project{ID: "p1", Name: "L", Slug: "l", RepoFullName: "acme/leadgen", Branch: "main",
		Preset: models.PresetGoBinary, BuildTarget: "./backend/cmd/server", Status: "active"})
	seedGitHubOwner(t, st, models.RoleOwner)
	cookie, _ := attachSession(t, srv, "u1")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/env/template", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `"file":"backend/.env.example"`) || !strings.Contains(body, `"key":"DATABASE_URL"`) || !strings.Contains(body, `"comment":"Wajib"`) {
		t.Fatalf("%d %s", rec.Code, body)
	}
}
