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

// stageLeftover writes the staging a failed deployment leaves behind: an
// unpacked artifact marked "stale" and its manifest with buildSettings.
func stageLeftover(t *testing.T, releasesDir string, proj *models.Project, buildSettings string, uploaded bool) {
	t.Helper()
	staging := filepath.Join(releasesDir, proj.ID, "staging", testCommitSHA)
	stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)
	if err := os.WriteFile(filepath.Join(staging, "unpacked", "index.html"), []byte("stale"), 0o640); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(&artifact.Manifest{
		SchemaVersion: 1, ProjectID: proj.ID, CommitSHA: testCommitSHA, Preset: proj.Preset,
		Artifact: "artifact.tar.gz", SHA256: strings.Repeat("b", 64), CreatedAt: time.Now().UTC().Format(time.RFC3339),
		BuildSettings: buildSettings,
	})
	if err := os.WriteFile(filepath.Join(staging, "manifest.json"), data, 0o640); err != nil {
		t.Fatal(err)
	}
	if uploaded {
		if err := os.WriteFile(filepath.Join(staging, artifact.UploadedMarker), nil, 0o640); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManualDeployReusesOrRebuildsStagedArtifact(t *testing.T) {
	newProj := func() *models.Project {
		return &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main",
			Preset: models.PresetReactStatic, OutputDir: "dist", Status: "active"}
	}
	old := newProj()
	old.OutputDir = "build"

	cases := []struct {
		name        string
		settings    string
		uploaded    bool
		wantBuild   bool
		wantContent string
	}{
		{"settings changed", build.SettingsFingerprint(old), false, true, "<html>built</html>"},
		{"same settings", build.SettingsFingerprint(newProj()), false, false, "stale"},
		{"uploaded artifact", "", true, false, "stale"},
		{"left by an older version", "", false, true, "<html>built</html>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sw := &mockSwitcher{}
			w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
			builder := &fakeBuilder{releasesDir: releasesDir}
			w.Builder = builder
			proj := newProj()
			dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, TriggerType: "manual", Status: models.StatusQueued, StartedAt: time.Now().UTC()}
			seedDeployment(t, st, proj, dep)
			stageLeftover(t, releasesDir, proj, c.settings, c.uploaded)

			if _, err := w.ProcessOnce(context.Background()); err != nil {
				t.Fatalf("deployment failed: %v", err)
			}
			if (builder.buildCalls == 1) != c.wantBuild {
				t.Fatalf("build calls = %d, want build %v", builder.buildCalls, c.wantBuild)
			}
			if data, err := os.ReadFile(filepath.Join(sw.switchedTo, "index.html")); err != nil || string(data) != c.wantContent {
				t.Fatalf("release content = %q (%v), want %q", data, err, c.wantContent)
			}
		})
	}
}
