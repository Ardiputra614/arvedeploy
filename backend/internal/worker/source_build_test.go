package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/artifact"
	"github.com/arvedeploy/arvedeploy/internal/build"
	"github.com/arvedeploy/arvedeploy/internal/models"
)

type fakeBuilder struct {
	releasesDir string
	resolveSHA  string
	resolveErr  error
	buildErr    error
	resolved    bool
	buildCalls  int
	builtSHA    string
	onBuild     func(project *models.Project, sha string) error
}

func (f *fakeBuilder) ResolveCommit(context.Context, *models.Project) (string, error) {
	f.resolved = true
	return f.resolveSHA, f.resolveErr
}

func (f *fakeBuilder) Build(ctx context.Context, project *models.Project, sha string) (*build.Result, error) {
	build.ReportPhase(ctx, models.PhaseCheckout)
	build.ReportPhase(ctx, models.PhaseBuild)
	f.buildCalls++
	f.builtSHA = sha
	if f.buildErr != nil {
		return nil, f.buildErr
	}
	if f.onBuild != nil {
		if err := f.onBuild(project, sha); err != nil {
			return nil, err
		}
	}
	staging := filepath.Join(f.releasesDir, project.ID, "staging", sha)
	unpacked := filepath.Join(staging, "unpacked")
	if err := os.MkdirAll(unpacked, 0o750); err != nil {
		return nil, err
	}
	entrypoint := ""
	if project.Preset == models.PresetReactStatic {
		if err := os.WriteFile(filepath.Join(unpacked, "index.html"), []byte("<html>built</html>"), 0o640); err != nil {
			return nil, err
		}
	} else {
		entrypoint = "app"
		if err := os.WriteFile(filepath.Join(unpacked, "app"), []byte("#!/bin/sh\ntrap 'exit 0' TERM\nsleep 30\n"), 0o755); err != nil {
			return nil, err
		}
	}
	digest := strings.Repeat("a", 64)
	manifest := &artifact.Manifest{
		SchemaVersion: 1,
		ProjectID:     project.ID,
		CommitSHA:     sha,
		Preset:        project.Preset,
		Artifact:      "artifact.tar.gz",
		SHA256:        digest,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Entrypoint:    entrypoint,
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(staging, "manifest.json"), data, 0o640); err != nil {
		return nil, err
	}
	return &build.Result{
		CommitSHA:  sha,
		StagingDir: staging,
		Manifest:   manifest,
		Log:        "fake build\ninstalled dependencies\n",
	}, nil
}

func TestGitHubWebhookSourceBuildDeploys(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	w.Builder = &fakeBuilder{releasesDir: releasesDir}

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, TriggerType: "github_webhook", Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err != nil {
		t.Fatalf("expected successful source deployment, got processed=%v err=%v", processed, err)
	}
	builder := w.Builder.(*fakeBuilder)
	if builder.buildCalls != 1 || builder.builtSHA != testCommitSHA {
		t.Fatalf("expected one build at %s, got calls=%d sha=%s", testCommitSHA, builder.buildCalls, builder.builtSHA)
	}
	if !sw.switched {
		t.Fatal("expected traffic switch after a successful source build")
	}
	if data, err := os.ReadFile(filepath.Join(sw.switchedTo, "index.html")); err != nil || string(data) != "<html>built</html>" {
		t.Fatalf("release does not contain build output: %v %q", err, data)
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusSuccess {
		t.Fatalf("expected SUCCESS, got %s (%s)", got.Status, got.ErrorMessage)
	}
	if got.ArtifactDigest != strings.Repeat("a", 64) {
		t.Fatalf("build digest was not recorded: %q", got.ArtifactDigest)
	}
}

func TestManualTriggerResolvesBranchHeadAndBuilds(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	builder := &fakeBuilder{releasesDir: releasesDir, resolveSHA: testCommitSHA}
	w.Builder = builder

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", Status: models.StatusQueued, TriggerType: "manual", StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err != nil {
		t.Fatalf("expected successful deployment, got processed=%v err=%v", processed, err)
	}
	if !builder.resolved {
		t.Fatal("expected branch head resolution for an empty commit sha")
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.CommitSHA != testCommitSHA {
		t.Fatalf("deployment commit was not resolved: %q", got.CommitSHA)
	}
	if !sw.switched {
		t.Fatal("expected traffic switch")
	}
}

func TestSourceBuildFailurePreservesActiveRelease(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	w.Builder = &fakeBuilder{releasesDir: releasesDir, buildErr: errors.New("npm run build failed")}

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, Status: "active"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, TriggerType: "github_webhook", Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	_ = st.CreateRelease(ctx, &models.Release{ID: "rel-old", ProjectID: "p1", IsActive: true, CreatedAt: time.Now().UTC()})

	processed, err := w.ProcessOnce(ctx)
	if !processed || err == nil {
		t.Fatalf("expected processed=true and build error, got processed=%v err=%v", processed, err)
	}
	if sw.switched {
		t.Fatal("traffic must not switch after a failed source build")
	}
	active, _ := st.GetActiveRelease(ctx, "p1")
	if active.ID != "rel-old" {
		t.Fatalf("previous release was not preserved: %+v", active)
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusFailed || !strings.Contains(got.ErrorMessage, "source build failed") {
		t.Fatalf("expected failed deployment with build error, got %s: %q", got.Status, got.ErrorMessage)
	}
}

func TestGitHubWebhookRebuildsInsteadOfUsingStaleStaging(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	w.Builder = &fakeBuilder{releasesDir: releasesDir}

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, Status: "active"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, TriggerType: "github_webhook", Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)

	stale := stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)
	if err := os.WriteFile(filepath.Join(stale, "index.html"), []byte("stale"), 0o640); err != nil {
		t.Fatal(err)
	}

	if _, err := w.ProcessOnce(ctx); err != nil {
		t.Fatalf("deployment failed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(sw.switchedTo, "index.html")); err != nil || string(data) != "<html>built</html>" {
		t.Fatalf("webhook deployment used stale staging instead of source build: %v %q", err, data)
	}
}

func TestSourceBuildDisabledFailsExplicitly(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, _ := newTestWorker(t, mockHealth{}, sw)

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, TriggerType: "github_webhook", Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)

	if _, err := w.ProcessOnce(ctx); err == nil {
		t.Fatal("expected source build to fail when no builder is configured")
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusFailed || !strings.Contains(got.ErrorMessage, "source builds are disabled") {
		t.Fatalf("expected explicit disabled error, got %s: %q", got.Status, got.ErrorMessage)
	}
}

func TestGoBinarySourceBuildStartsBuiltEntrypoint(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	w.Runtime.DryRun = false
	w.Builder = &fakeBuilder{releasesDir: releasesDir}

	proj := &models.Project{ID: "p1", Name: "Go", Slug: "go", RepoFullName: "acme/api", Branch: "main", Preset: models.PresetGoBinary, Status: "ready", HealthCheckPath: "/health"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, TriggerType: "github_webhook", Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)

	if _, err := w.ProcessOnce(ctx); err != nil {
		t.Fatalf("deployment failed: %v", err)
	}
	active, err := st.GetActiveRelease(ctx, proj.ID)
	if err != nil || !active.IsActive {
		t.Fatalf("expected active release: %+v %v", active, err)
	}
	state, err := w.Runtime.LoadProcessState(proj.ID, active.ID)
	if err != nil {
		t.Fatalf("load process state: %v", err)
	}
	defer func() { _ = w.Runtime.StopProcess(state) }()
	if !w.Runtime.IsProcessRunning(proj.ID, active.ID) {
		t.Fatal("expected source-built Go binary to be running")
	}
	if !strings.Contains(active.ArtifactPath, filepath.Join("releases")) {
		t.Fatalf("unexpected release path %s", active.ArtifactPath)
	}
}
