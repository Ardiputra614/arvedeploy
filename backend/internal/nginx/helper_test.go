package nginx

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type recordingRunner struct {
	calls []string
	err   error
}

func (r *recordingRunner) Run(_ context.Context, name string, args ...string) error {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	return r.err
}

func helperConfig(t *testing.T) (HelperConfig, *recordingRunner) {
	runner := &recordingRunner{}
	return HelperConfig{SitesDir: t.TempDir(), ReleasesDir: "/srv/releases", CertRoot: t.TempDir(), Runner: runner}, runner
}

// The unprivileged side and the root side must agree on every kind of site.
func TestHelperRoundTrip(t *testing.T) {
	c, runner := helperConfig(t)
	m := &Manager{SitesDir: "/nonexistent", Runner: nil, Helper: func(ctx context.Context, req SiteRequest) error {
		raw, _ := json.Marshal(req)
		return HandleSiteRequest(ctx, strings.NewReader(string(raw)), c)
	}}
	certDir := filepath.Join(c.CertRoot, "app.example.com")
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"fullchain.pem", "privkey.pem"} {
		if err := os.WriteFile(filepath.Join(certDir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	site := "proj_0a1b-app.example.com"
	file := filepath.Join(c.SitesDir, site+".conf")
	for name, cfg := range map[string]SiteConfig{
		"native": {Hostname: "app.example.com", UpstreamURL: "http://127.0.0.1:30123"},
		"tls": {Hostname: "app.example.com", UpstreamURL: "http://127.0.0.1:30123", EnableTLS: true,
			SSLCertPath: filepath.Join(certDir, "fullchain.pem"), SSLKeyPath: filepath.Join(certDir, "privkey.pem")},
		"static":      {Hostname: "app.example.com", IsStatic: true, StaticRoot: "/srv/releases/proj_0a1b/current"},
		"maintenance": {Hostname: "app.example.com", UpstreamURL: "http://127.0.0.1:30123", Maintenance: true},
	} {
		if err := m.ApplySiteConfig(context.Background(), site, cfg); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want, err := RenderSiteConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(file); string(got) != want {
			t.Fatalf("%s: helper wrote a different site:\n%s", name, got)
		}
	}
	if len(runner.calls) != 8 || runner.calls[0] != "nginx -t" || runner.calls[1] != "systemctl reload nginx" {
		t.Fatalf("calls: %v", runner.calls)
	}
	if err := m.RemoveSiteConfig(context.Background(), site); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("site was not removed: %v", err)
	}
}

func TestHelperRejectsUnsafeRequests(t *testing.T) {
	c, runner := helperConfig(t)
	for name, body := range map[string]string{
		"traversal":      `{"op":"apply","project_id":"proj_../../x","hostname":"a.example.com","port":30001}`,
		"foreign name":   `{"op":"remove","project_id":"arvedeploy","hostname":"a.example.com"}`,
		"injection":      `{"op":"apply","project_id":"proj_1","hostname":"a.example.com;}","port":30001}`,
		"panel upstream": `{"op":"apply","project_id":"proj_1","hostname":"a.example.com","port":8080}`,
		"no upstream":    `{"op":"apply","project_id":"proj_1","hostname":"a.example.com"}`,
		"own path":       `{"op":"apply","project_id":"proj_1","hostname":"a.example.com","static":true,"static_root":"/etc"}`,
		"no certificate": `{"op":"apply","project_id":"proj_1","hostname":"a.example.com","port":30001,"tls":true}`,
		"unknown op":     `{"op":"write","project_id":"proj_1","hostname":"a.example.com","port":30001}`,
		"not json":       `server { }`,
		"too large":      `{"op":"apply","hostname":"` + strings.Repeat("a", 5000) + `"}`,
	} {
		if err := HandleSiteRequest(context.Background(), strings.NewReader(body), c); err == nil {
			t.Errorf("%s: request must be refused", name)
		}
	}
	if entries, _ := os.ReadDir(c.SitesDir); len(entries) != 0 || len(runner.calls) != 0 {
		t.Fatalf("refused requests changed something: %v %v", entries, runner.calls)
	}
}

func TestHelperRollsBackWhenNginxRejects(t *testing.T) {
	c, runner := helperConfig(t)
	runner.err = errors.New("bad config")
	body := `{"op":"apply","project_id":"proj_1","hostname":"a.example.com","port":30001}`
	if err := HandleSiteRequest(context.Background(), strings.NewReader(body), c); err == nil {
		t.Fatal("expected the nginx error")
	}
	if entries, _ := os.ReadDir(c.SitesDir); len(entries) != 0 {
		t.Fatalf("site left behind: %v", entries)
	}
}
