package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

func TestAppLogsMasksEnvValuesAndNeedsEnvManage(t *testing.T) {
	st := store.NewMemoryStore()
	seedProjectAndDomain(t, st, "active")
	ctx := context.Background()
	_ = st.AddMembership(ctx, &models.Membership{ID: "m2", UserID: "viewer", Role: models.RoleViewer, ScopeType: "global"})
	if err := st.CreateRelease(ctx, &models.Release{ID: "r1", ProjectID: "p1", IsActive: true, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, st)
	for key, val := range map[string]string{
		"IPAYMU_KEY":   "SANDBOX-abcdef123456",
		"DATABASE_URL": "postgres://app:s3cretpass@127.0.0.1/app",
		"IPAYMU_MODE":  "fake",
	} {
		ct, err := crypto.EncryptAESGCM(srv.MasterKey, []byte(val))
		if err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertEnvVar(ctx, &models.EnvVar{ID: key, ProjectID: "p1", Key: key, Scope: "runtime", Ciphertext: ct}); err != nil {
			t.Fatal(err)
		}
	}
	logPath := srv.Runtime.LogPath("p1", "r1")
	_ = os.MkdirAll(filepath.Dir(logPath), 0o750)
	body := "listening on :8080\nlevel=ERROR msg=\"iPaymu gagal\" key=SANDBOX-abcdef123456 mode=fake\npq: password s3cretpass rejected\n"
	if err := os.WriteFile(logPath, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}

	get := func(user string) *httptest.ResponseRecorder {
		cookie, _ := attachSession(t, srv, user)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/p1/app-logs", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	if rec := get("viewer"); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer: expected 403, got %d", rec.Code)
	}
	rec := get("u1")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		ReleaseID string   `json:"release_id"`
		Lines     []string `json:"lines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(resp.Lines, "\n")
	if resp.ReleaseID != "r1" || len(resp.Lines) != 3 || !strings.Contains(joined, "iPaymu gagal") {
		t.Fatalf("unexpected response %s", rec.Body.String())
	}
	if strings.Contains(joined, "abcdef123456") || strings.Contains(joined, "s3cretpass") {
		t.Fatalf("secret leaked: %s", joined)
	}
	if !strings.Contains(joined, "mode=fake") {
		t.Fatalf("short values must stay readable: %s", joined)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing no-store")
	}
}
