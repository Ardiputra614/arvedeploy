package drivebackup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeGoogle struct {
	polls   int
	files   []remoteFile
	deleted []string
	stored  string
	revoked bool
}

func (g *fakeGoogle) client(t *testing.T) *Client {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		if r.URL.Path != "/device/code" && r.URL.Path != "/token" && r.Header.Get("Authorization") != "Bearer at" {
			reply(401, map[string]any{"error": map[string]any{"message": "no token"}})
			return
		}
		switch {
		case r.URL.Path == "/device/code":
			if r.FormValue("scope") != scope {
				reply(400, map[string]string{"error": "invalid_scope"})
				return
			}
			reply(200, map[string]any{"device_code": "dc", "user_code": "ABCD-EFGH", "verification_url": "https://www.google.com/device", "expires_in": 600, "interval": 5})
		case r.URL.Path == "/token" && r.FormValue("grant_type") == "refresh_token":
			if g.revoked {
				reply(400, map[string]string{"error": "invalid_grant"})
				return
			}
			reply(200, map[string]string{"access_token": "at"})
		case r.URL.Path == "/token":
			g.polls++
			if g.polls < 3 {
				reply(428, map[string]string{"error": "authorization_pending"})
				return
			}
			reply(200, map[string]string{"refresh_token": "rt", "access_token": "at"})
		case r.URL.Path == "/drive/v3/files" && r.Method == http.MethodPost:
			reply(200, map[string]string{"id": "folder1"})
		case r.URL.Path == "/drive/v3/files/gone":
			reply(404, map[string]any{"error": map[string]any{"message": "not found"}})
		case r.URL.Path == "/drive/v3/files/folder1" && r.Method == http.MethodGet:
			reply(200, map[string]any{"id": "folder1"})
		case r.URL.Path == "/upload/drive/v3/files" && r.Method == http.MethodPost:
			w.Header().Set("Location", srv.URL+"/upload/session")
		case r.URL.Path == "/upload/session":
			body, _ := io.ReadAll(r.Body)
			g.stored = string(body)
			reply(200, map[string]string{"id": "f1", "size": fmt.Sprint(len(body))})
		case r.URL.Path == "/drive/v3/files" && r.Method == http.MethodGet:
			reply(200, map[string]any{"files": g.files})
		case r.Method == http.MethodDelete:
			g.deleted = append(g.deleted, strings.TrimPrefix(r.URL.Path, "/drive/v3/files/"))
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			reply(500, nil)
		}
	}))
	t.Cleanup(srv.Close)
	c := New()
	c.OAuth, c.API = srv.URL, srv.URL
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

func TestConnectUploadPrune(t *testing.T) {
	ctx := context.Background()
	g := &fakeGoogle{}
	c := g.client(t)
	cfg := &Config{ClientID: "id", ClientSecret: "secret", FolderID: "gone"}
	var code string
	if err := c.Connect(ctx, cfg, func(_, userCode string) { code = userCode }); err != nil {
		t.Fatal(err)
	}
	if code != "ABCD-EFGH" || cfg.RefreshToken != "rt" || g.polls != 3 {
		t.Fatalf("code %q token %q polls %d", code, cfg.RefreshToken, g.polls)
	}

	dir := t.TempDir()
	file := filepath.Join(dir, "arvedeploy-backup-x.tar.gz.enc")
	if err := os.WriteFile(file, []byte("encrypted bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	size, err := c.Upload(ctx, cfg, file)
	if err != nil || size != 15 || g.stored != "encrypted bytes" || cfg.FolderID != "folder1" {
		t.Fatalf("upload: %d %v %q folder %q", size, err, g.stored, cfg.FolderID)
	}

	// Ten old backups and one foreign file: the newest 7 backups stay.
	old := time.Now().Add(-100 * 24 * time.Hour)
	for i := 0; i < 10; i++ {
		g.files = append(g.files, remoteFile{ID: fmt.Sprintf("b%d", i), Name: "arvedeploy-backup-y", Created: old.Add(time.Duration(i) * time.Hour)})
	}
	g.files = append(g.files, remoteFile{ID: "mine", Name: "catatan.txt", Created: old})
	n, err := c.Prune(ctx, cfg)
	slices.Sort(g.deleted)
	if err != nil || n != 3 || !slices.Equal(g.deleted, []string{"b0", "b1", "b2"}) {
		t.Fatalf("prune: %d %v %v", n, err, g.deleted)
	}

	g.revoked = true
	if _, err := c.Upload(ctx, cfg, file); err == nil || !strings.Contains(err.Error(), "connect again") {
		t.Fatalf("revoked: %v", err)
	}

	path := filepath.Join(dir, "drive.json")
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	got, loadErr := Load(path)
	if err != nil || loadErr != nil || info.Mode().Perm() != 0o600 || *got != *cfg {
		t.Fatalf("saved config: %v %v %+v", err, loadErr, got)
	}
}
