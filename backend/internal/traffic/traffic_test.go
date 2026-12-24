package traffic

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/nginx"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

type fakeRunner struct {
	calls []string
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) error {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	return nil
}

func newTestSwitcher(t *testing.T, preset models.RuntimePreset, domains ...string) (*Switcher, *store.MemoryStore, *models.Project, string) {
	t.Helper()
	st := store.NewMemoryStore()
	ctx := context.Background()
	proj := &models.Project{ID: "p1", Name: "App", Slug: "app", Preset: preset, Status: "active"}
	if err := st.CreateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	for i, hostname := range domains {
		d := &models.Domain{ID: fmt.Sprintf("d%d", i+1), ProjectID: proj.ID, Hostname: hostname, CreatedAt: time.Now().UTC()}
		if err := st.CreateDomain(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	releasesDir := t.TempDir()
	sitesDir := t.TempDir()
	return &Switcher{
		Runtime: &runtime.Manager{ReleasesDir: releasesDir},
		Nginx:   &nginx.Manager{SitesDir: sitesDir, Runner: &fakeRunner{}},
		Store:   st,
		SSLMode: "off",
	}, st, proj, releasesDir
}

func TestSwitchNativeAppliesUpstreamPerDomain(t *testing.T) {
	ctx := context.Background()
	sw, _, proj, _ := newTestSwitcher(t, models.PresetGoBinary, "app.example.com", "www.example.com")
	runner := &fakeRunner{}
	sw.Nginx.Runner = runner

	if err := sw.Switch(ctx, proj, &models.Release{ID: "rel-2", ProjectID: proj.ID, Port: 34567}); err != nil {
		t.Fatalf("switch native: %v", err)
	}
	files, err := os.ReadDir(sw.Nginx.SitesDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("expected one site per domain, got %d", len(files))
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(sw.Nginx.SitesDir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "proxy_pass http://127.0.0.1:34567;") {
			t.Fatalf("site %s does not point at candidate port: %s", f.Name(), data)
		}
	}
	if len(runner.calls) != 4 {
		t.Fatalf("expected nginx -t and reload per domain, got %v", runner.calls)
	}

	if err := sw.Revert(ctx, proj, &models.Release{ID: "rel-1", ProjectID: proj.ID, Port: 30001}); err != nil {
		t.Fatalf("revert native: %v", err)
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(sw.Nginx.SitesDir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "proxy_pass http://127.0.0.1:30001;") {
			t.Fatalf("site %s was not reverted: %s", f.Name(), data)
		}
	}
}

func TestSwitchNativeRequiresPortAndDomain(t *testing.T) {
	ctx := context.Background()
	sw, _, proj, _ := newTestSwitcher(t, models.PresetGoBinary, "app.example.com")
	if err := sw.Switch(ctx, proj, &models.Release{ID: "rel-2", ProjectID: proj.ID, Port: 0}); err == nil {
		t.Fatal("expected missing port to fail")
	}

	sw, _, proj, _ = newTestSwitcher(t, models.PresetGoBinary)
	if err := sw.Switch(ctx, proj, &models.Release{ID: "rel-2", ProjectID: proj.ID, Port: 30001}); err == nil {
		t.Fatal("expected missing domain to fail")
	}
}

func TestSwitchStaticUpdatesSymlinkAndSiteRoot(t *testing.T) {
	ctx := context.Background()
	sw, _, proj, releasesDir := newTestSwitcher(t, models.PresetReactStatic, "app.example.com")
	releaseDir := filepath.Join(releasesDir, proj.ID, "releases", "rel-1")
	if err := os.MkdirAll(releaseDir, 0o750); err != nil {
		t.Fatal(err)
	}

	if err := sw.Switch(ctx, proj, &models.Release{ID: "rel-1", ProjectID: proj.ID, ArtifactPath: releaseDir}); err != nil {
		t.Fatalf("switch static: %v", err)
	}
	current, err := os.Readlink(filepath.Join(releasesDir, proj.ID, "current"))
	if err != nil {
		t.Fatalf("read current symlink: %v", err)
	}
	if current != releaseDir {
		t.Fatalf("current = %q, want %q", current, releaseDir)
	}
	files, err := os.ReadDir(sw.Nginx.SitesDir)
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one site config, got %d (err=%v)", len(files), err)
	}
	data, err := os.ReadFile(filepath.Join(sw.Nginx.SitesDir, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "root "+filepath.Join(releasesDir, proj.ID, "current")+";") {
		t.Fatalf("static site does not use current symlink: %s", data)
	}
}

func TestClearRemovesSiteConfigsAndSymlink(t *testing.T) {
	ctx := context.Background()
	sw, _, proj, releasesDir := newTestSwitcher(t, models.PresetReactStatic, "app.example.com")
	releaseDir := filepath.Join(releasesDir, proj.ID, "releases", "rel-1")
	if err := os.MkdirAll(releaseDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := sw.Switch(ctx, proj, &models.Release{ID: "rel-1", ProjectID: proj.ID, ArtifactPath: releaseDir}); err != nil {
		t.Fatalf("switch static: %v", err)
	}
	if err := sw.Clear(ctx, proj); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(releasesDir, proj.ID, "current")); !os.IsNotExist(err) {
		t.Fatalf("expected current symlink to be removed, stat err=%v", err)
	}
	files, err := os.ReadDir(sw.Nginx.SitesDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("expected all site configs to be removed, got %d", len(files))
	}
}

func TestRemoveDomainOnlyRemovesMatchingSite(t *testing.T) {
	ctx := context.Background()
	sw, _, proj, _ := newTestSwitcher(t, models.PresetGoBinary, "app.example.com", "www.example.com")
	if err := sw.Switch(ctx, proj, &models.Release{ID: "rel-1", ProjectID: proj.ID, Port: 30001}); err != nil {
		t.Fatalf("switch: %v", err)
	}
	if err := sw.RemoveDomain(ctx, proj, "app.example.com"); err != nil {
		t.Fatalf("remove domain: %v", err)
	}
	files, err := os.ReadDir(sw.Nginx.SitesDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != proj.ID+"-www.example.com.conf" {
		t.Fatalf("expected only the www site to remain, got %+v", files)
	}
}

// A deploy switches traffic with the project it loaded before the build; the
// maintenance page switched on meanwhile must stay, and only for that project.
func TestSwitchUsesCurrentMaintenanceMode(t *testing.T) {
	ctx := context.Background()
	sw, st, proj, _ := newTestSwitcher(t, models.PresetGoBinary, "app.example.com")
	if err := st.SetProjectMaintenance(ctx, proj.ID, true); err != nil {
		t.Fatal(err)
	}
	stale := *proj
	stale.Maintenance = false
	if err := st.UpdateProject(ctx, &stale); err != nil {
		t.Fatal(err)
	}
	release := &models.Release{ID: "r1", ProjectID: proj.ID, Port: 41000}
	for _, on := range []bool{true, false} {
		if err := st.SetProjectMaintenance(ctx, proj.ID, on); err != nil {
			t.Fatal(err)
		}
		stale.Maintenance = !on
		if err := sw.Switch(ctx, &stale, release); err != nil {
			t.Fatal(err)
		}
		conf, err := os.ReadFile(filepath.Join(sw.Nginx.SitesDir, "p1-app.example.com.conf"))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(conf), "/__arvedeploy/maintenance"); got != on {
			t.Fatalf("maintenance page = %v, want %v:\n%s", got, on, conf)
		}
	}
}
