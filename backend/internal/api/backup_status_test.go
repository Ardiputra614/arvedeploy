package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/serverbackup"
)

func TestBackupProblemsAreOwnerNotifications(t *testing.T) {
	f := newDBFixture(t)
	cookies := map[string]*http.Cookie{}
	get := func(user string) string {
		t.Helper()
		if cookies[user] == nil {
			cookies[user], _ = attachSession(t, f.srv, user)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/notifications", nil)
		req.AddCookie(cookies[user])
		rec := httptest.NewRecorder()
		f.srv.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if body := get("u1"); strings.Contains(body, "backup-") {
		t.Fatalf("no backup set up = %s", body)
	}
	status := &serverbackup.Status{Enabled: true, LastRunAt: time.Now(), LastError: "unggah ke Google Drive gagal"}
	if err := serverbackup.SaveStatus(filepath.Join(f.srv.Cfg.DataDir, backupStatusFile), status, ""); err != nil {
		t.Fatal(err)
	}
	if body := get("u1"); !strings.Contains(body, "unggah ke Google Drive gagal") || !strings.Contains(body, "critical") {
		t.Fatalf("owner = %s", body)
	}
	if body := get("adm"); strings.Contains(body, "backup-failed") {
		t.Fatalf("admin = %s", body)
	}
}
