package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/artifact"
	"github.com/arvedeploy/arvedeploy/internal/build"
	"github.com/arvedeploy/arvedeploy/internal/models"
)

func stageGitHubBuild(t *testing.T, releasesDir string, proj *models.Project) {
	t.Helper()
	staging := filepath.Join(releasesDir, proj.ID, "staging", testCommitSHA)
	if err := os.MkdirAll(filepath.Join(staging, "unpacked"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "unpacked", "index.html"), []byte("gh"), 0o640); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(&artifact.Manifest{
		SchemaVersion: 1, ProjectID: proj.ID, CommitSHA: testCommitSHA, Preset: proj.Preset,
		SHA256: strings.Repeat("a", 64), BuildSettings: build.SettingsFingerprint(proj),
		RuntimeTool: "node", RuntimeVersion: "22.11.0",
	})
	if err := os.WriteFile(filepath.Join(staging, "manifest.json"), data, 0o640); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubModeNeverBuildsHere(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		staged bool
		change bool // build settings changed after the build
		want   models.DeploymentStatus
	}{
		{"build arrived", true, false, models.StatusSuccess},
		{"no build", false, false, models.StatusFailed},
		{"other settings", true, true, models.StatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, st, releasesDir := newTestWorker(t, mockHealth{}, &mockSwitcher{})
			builder := &fakeBuilder{releasesDir: releasesDir}
			w.Builder = builder
			installed := ""
			w.EnsureToolchain = func(_ context.Context, name, version string) error {
				installed = name + " " + version
				return nil
			}
			proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, Status: "ready"}
			seedDeployment(t, st, proj, &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, TriggerType: "github_webhook", Status: models.StatusQueued, StartedAt: time.Now().UTC()})
			if err := st.SetProjectBuildMode(ctx, "p1", models.BuildModeGitHub); err != nil {
				t.Fatal(err)
			}
			if tc.staged {
				stageGitHubBuild(t, releasesDir, proj)
			}
			if tc.change {
				p, _ := st.GetProject(ctx, "p1")
				p.OutputDir = "build"
				_ = st.UpdateProject(ctx, p)
			}
			_, _ = w.ProcessOnce(ctx)
			got, _ := st.GetDeployment(ctx, "dep-1")
			if got.Status != tc.want {
				t.Fatalf("got %s (%s)", got.Status, got.ErrorMessage)
			}
			if builder.buildCalls != 0 || builder.resolved {
				t.Fatal("the server built a project that is built on GitHub")
			}
			if tc.want == models.StatusSuccess && installed != "node 22.11.0" {
				t.Fatalf("runtime toolchain: %q", installed)
			}
		})
	}
}

func TestExpireGitHubBuilds(t *testing.T) {
	ctx := context.Background()
	w, st, _ := newTestWorker(t, mockHealth{}, &mockSwitcher{})
	if err := st.CreateProject(ctx, &models.Project{ID: "p1", Name: "Web", Slug: "web"}); err != nil {
		t.Fatal(err)
	}
	for id, age := range map[string]time.Duration{"old": time.Hour, "new": time.Minute} {
		if err := st.CreateDeployment(ctx, &models.Deployment{ID: id, ProjectID: "p1", Status: models.StatusQueued, Phase: models.PhaseGitHubBuild, StartedAt: time.Now().UTC().Add(-age)}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := w.ExpireGitHubBuilds(ctx); err != nil || n != 1 {
		t.Fatalf("expired %d, %v", n, err)
	}
	if d, _ := st.GetDeployment(ctx, "old"); d.Status != models.StatusFailed || !strings.Contains(d.ErrorMessage, "Actions") {
		t.Fatalf("old: %+v", d)
	}
	if d, _ := st.GetDeployment(ctx, "new"); d.Status != models.StatusQueued {
		t.Fatalf("new: %+v", d)
	}
	if n, _ := st.ListNotifications(ctx, 10); len(n) != 1 {
		t.Fatalf("notifications: %d", len(n))
	}
}
