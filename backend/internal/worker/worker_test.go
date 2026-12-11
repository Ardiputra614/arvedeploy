package worker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/admission"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

const testCommitSHA = "0123456789012345678901234567890123456789"

type mockMetrics struct {
	freeDisk uint64
	freeMem  uint64
}

func (m mockMetrics) Snapshot(string) (admission.SystemMetrics, error) {
	return admission.SystemMetrics{
		FreeDiskBytes: m.freeDisk,
		FreeMemBytes:  m.freeMem,
		TotalMemBytes: 2 * 1024 * 1024 * 1024,
	}, nil
}

type mockHealth struct{ err error }

func (m mockHealth) Check(context.Context, *models.Project, *models.Release) error { return m.err }

type mockSwitcher struct {
	switched   bool
	reverted   bool
	cleared    bool
	switchedTo string
	switchErr  error
}

func (m *mockSwitcher) Switch(_ context.Context, _ *models.Project, candidate *models.Release) error {
	m.switched = true
	m.switchedTo = candidate.ArtifactPath
	return m.switchErr
}
func (m *mockSwitcher) Revert(context.Context, *models.Project, *models.Release) error {
	m.reverted = true
	return nil
}
func (m *mockSwitcher) Clear(context.Context, *models.Project) error {
	m.cleared = true
	return nil
}

// seqHealth returns a scripted sequence of health-check results so a test can
// pass the pre-switch check and fail the post-switch verification.
type seqHealth struct {
	errs []error
	n    int
}

func (h *seqHealth) Check(context.Context, *models.Project, *models.Release) error {
	err := h.errs[h.n]
	if h.n < len(h.errs)-1 {
		h.n++
	}
	return err
}

// newTestWorker wires a worker backed by the memory store and a temporary
// releases directory so the real materialization code runs.
func newTestWorker(t *testing.T, health HealthChecker, sw TrafficSwitcher) (*Worker, *store.MemoryStore, string) {
	t.Helper()
	st := store.NewMemoryStore()
	releasesDir := t.TempDir()
	w := &Worker{
		ID:        "w1",
		Store:     st,
		Admission: &admission.Controller{Provider: mockMetrics{freeDisk: 10 << 30, freeMem: 512 << 20}, MinFreeDiskBytes: 2 << 30},
		Runtime:   &runtime.Manager{ReleasesDir: releasesDir, DryRun: true},
		Health:    health,
		Switcher:  sw,
		DataDir:   t.TempDir(),
		Logger:    slog.Default(),
		// Never look at the machine's real /etc/letsencrypt in tests.
		CertRoot: t.TempDir(),
	}
	return w, st, releasesDir
}

func seedDeployment(t *testing.T, st *store.MemoryStore, proj *models.Project, dep *models.Deployment) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateProject(ctx, proj); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if err := st.CreateDeployment(ctx, dep); err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	job := &models.Job{ID: "job-" + dep.ID, ProjectID: proj.ID, DeploymentID: dep.ID, Status: "pending", CreatedAt: time.Now().UTC()}
	if err := st.EnqueueJob(ctx, job); err != nil {
		t.Fatalf("enqueue job: %v", err)
	}
}

func stageStaticArtifact(t *testing.T, releasesDir, projectID, commitSHA string) string {
	t.Helper()
	staging := filepath.Join(releasesDir, projectID, "staging", commitSHA, "unpacked")
	if err := os.MkdirAll(staging, 0o750); err != nil {
		t.Fatalf("create staging dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staging, "index.html"), []byte("<html>ok</html>"), 0o640); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	return staging
}

func TestFailedHealthCheckPreservesActiveRelease(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{err: errors.New("connection refused")}, sw)

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"}
	dep := &models.Deployment{ID: "dep-new", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)
	_ = st.CreateRelease(ctx, &models.Release{ID: "rel-old", ProjectID: "p1", IsActive: true, CreatedAt: time.Now().UTC()})

	processed, err := w.ProcessOnce(ctx)
	if !processed || err == nil {
		t.Fatalf("expected processed=true and health error, got processed=%v err=%v", processed, err)
	}
	if sw.switched {
		t.Fatal("traffic must NOT switch when candidate health check fails")
	}
	active, _ := st.GetActiveRelease(ctx, "p1")
	if active.ID != "rel-old" {
		t.Fatalf("expected active release rel-old to remain active, got %s", active.ID)
	}
	got, _ := st.GetDeployment(ctx, "dep-new")
	if got.Status != models.StatusFailed {
		t.Fatalf("expected deployment status FAILED, got %s", got.Status)
	}
}

func TestStaticDeploymentMaterializesAndActivates(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	staging := stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err != nil {
		t.Fatalf("expected processed=true and no error, got processed=%v err=%v", processed, err)
	}
	if !sw.switched {
		t.Fatal("expected traffic switch for successful static deployment")
	}
	if filepath.Dir(sw.switchedTo) != filepath.Join(releasesDir, proj.ID, "releases") {
		t.Fatalf("release was not materialized under releases dir: %s", sw.switchedTo)
	}
	if _, err := os.Stat(filepath.Join(sw.switchedTo, "index.html")); err != nil {
		t.Fatalf("materialized release missing index.html: %v", err)
	}
	if _, err := os.Stat(staging); !os.IsNotExist(err) {
		t.Fatalf("expected staging to be cleaned up, stat err=%v", err)
	}

	active, err := st.GetActiveRelease(ctx, "p1")
	if err != nil || !active.IsActive {
		t.Fatalf("expected an active release, got %+v err=%v", active, err)
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusSuccess {
		t.Fatalf("expected deployment SUCCESS, got %s", got.Status)
	}
	if got.ReleaseID == "" || got.ReleaseID != active.ID {
		t.Fatalf("deployment release id %q does not match active release %q", got.ReleaseID, active.ID)
	}
}

func TestStaticDeploymentMissingArtifactFails(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, _ := newTestWorker(t, mockHealth{}, sw)

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err == nil {
		t.Fatalf("expected processed=true and materialization error, got processed=%v err=%v", processed, err)
	}
	if sw.switched {
		t.Fatal("traffic must NOT switch when the staged artifact is missing")
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusFailed {
		t.Fatalf("expected deployment FAILED, got %s", got.Status)
	}
	if !strings.Contains(got.ErrorMessage, "materialize staged artifact") {
		t.Fatalf("expected materialization error, got %q", got.ErrorMessage)
	}
}

func stageExecutableArtifact(t *testing.T, releasesDir, projectID, commitSHA string) string {
	t.Helper()
	staging := filepath.Join(releasesDir, projectID, "staging", commitSHA, "unpacked")
	if err := os.MkdirAll(staging, 0o750); err != nil {
		t.Fatalf("create staging dir: %v", err)
	}
	script := "#!/bin/sh\ntrap 'exit 0' TERM\nsleep 30\n"
	if err := os.WriteFile(filepath.Join(staging, "app"), []byte(script), 0o755); err != nil {
		t.Fatalf("write executable: %v", err)
	}
	return staging
}

func TestUnsupportedPresetFailsExplicitly(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, _ := newTestWorker(t, mockHealth{}, sw)

	proj := &models.Project{ID: "p1", Name: "Container", Slug: "container", Preset: models.PresetGoContainer, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err == nil {
		t.Fatalf("expected processed=true and unsupported preset error, got processed=%v err=%v", processed, err)
	}
	if sw.switched {
		t.Fatal("traffic must NOT switch for unsupported presets")
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusFailed {
		t.Fatalf("expected deployment FAILED, got %s", got.Status)
	}
	if !strings.Contains(got.ErrorMessage, "not supported") {
		t.Fatalf("expected explicit unsupported preset error, got %q", got.ErrorMessage)
	}
}

func TestGoBinaryDeploymentStartsProcessAndActivates(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	w.Runtime.DryRun = false

	proj := &models.Project{ID: "p1", Name: "Go", Slug: "go", Preset: models.PresetGoBinary, Status: "ready", HealthCheckPath: "/health"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	stageExecutableArtifact(t, releasesDir, proj.ID, testCommitSHA)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err != nil {
		t.Fatalf("expected processed=true and no error, got processed=%v err=%v", processed, err)
	}
	if !sw.switched {
		t.Fatal("expected traffic switch for successful go-binary deployment")
	}
	active, err := st.GetActiveRelease(ctx, proj.ID)
	if err != nil || !active.IsActive {
		t.Fatalf("expected an active release, got %+v err=%v", active, err)
	}
	if active.Port < 30000 || active.Port > 39999 {
		t.Fatalf("expected allocated port in range, got %d", active.Port)
	}
	state, err := w.Runtime.LoadProcessState(proj.ID, active.ID)
	if err != nil {
		t.Fatalf("load process state: %v", err)
	}
	defer func() { _ = w.Runtime.StopProcess(state) }()
	if !w.Runtime.IsProcessRunning(proj.ID, active.ID) {
		t.Fatal("expected candidate process to be running")
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusSuccess {
		t.Fatalf("expected deployment SUCCESS, got %s (%s)", got.Status, got.ErrorMessage)
	}
}

func TestGoBinaryHealthFailureStopsCandidateProcess(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{err: errors.New("connection refused")}, sw)
	w.Runtime.DryRun = false

	proj := &models.Project{ID: "p1", Name: "Go", Slug: "go", Preset: models.PresetGoBinary, Status: "ready", HealthCheckPath: "/health"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	stageExecutableArtifact(t, releasesDir, proj.ID, testCommitSHA)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err == nil {
		t.Fatalf("expected processed=true and health error, got processed=%v err=%v", processed, err)
	}
	if sw.switched {
		t.Fatal("traffic must NOT switch when candidate health check fails")
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusFailed {
		t.Fatalf("expected deployment FAILED, got %s", got.Status)
	}
	if got.ReleaseID == "" {
		t.Fatal("expected failed deployment to record candidate release id")
	}
	state, err := w.Runtime.LoadProcessState(proj.ID, got.ReleaseID)
	if err != nil {
		t.Fatalf("load process state: %v", err)
	}
	if w.Runtime.IsProcessRunning(proj.ID, got.ReleaseID) {
		_ = w.Runtime.StopProcess(state)
		t.Fatal("candidate process must be stopped after health failure")
	}
}

func TestGoBinarySuccessStopsPreviousProcess(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	w.Runtime.DryRun = false

	oldDir := filepath.Join(releasesDir, "p1", "releases", "rel-old")
	if err := os.MkdirAll(oldDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "app"), []byte("#!/bin/sh\ntrap 'exit 0' TERM\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldPort, err := w.Runtime.AllocatePort(40000, 40100)
	if err != nil {
		t.Fatal(err)
	}
	oldState, err := w.Runtime.StartProcess(ctx, "p1", "rel-old", oldDir, "app", nil, oldPort)
	if err != nil {
		t.Fatalf("start previous process: %v", err)
	}
	defer func() { _ = w.Runtime.StopProcess(oldState) }()

	proj := &models.Project{ID: "p1", Name: "Go", Slug: "go", Preset: models.PresetGoBinary, Status: "active", HealthCheckPath: "/health"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	_ = st.CreateRelease(ctx, &models.Release{ID: "rel-old", ProjectID: "p1", ArtifactPath: oldDir, Port: oldPort, IsActive: true, CreatedAt: time.Now().UTC()})
	stageExecutableArtifact(t, releasesDir, proj.ID, testCommitSHA)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err != nil {
		t.Fatalf("expected processed=true and no error, got processed=%v err=%v", processed, err)
	}
	if w.Runtime.IsProcessRunning("p1", "rel-old") {
		t.Fatal("previous release process must be stopped after activation")
	}
	active, err := st.GetActiveRelease(ctx, proj.ID)
	if err != nil || active.ID == "rel-old" {
		t.Fatalf("expected new active release, got %+v err=%v", active, err)
	}
	if state, err := w.Runtime.LoadProcessState(proj.ID, active.ID); err == nil {
		defer func() { _ = w.Runtime.StopProcess(state) }()
	}
}

func TestFirstReleaseSwitchFailureClearsTraffic(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{switchErr: errors.New("nginx reload failed")}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err == nil {
		t.Fatalf("expected processed=true and switch error, got processed=%v err=%v", processed, err)
	}
	if sw.reverted {
		t.Fatal("must not revert when there is no previous release")
	}
	if !sw.cleared {
		t.Fatal("expected traffic to be cleared when the first release fails")
	}
	if _, err := st.GetActiveRelease(ctx, proj.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected no active release, got err=%v", err)
	}
}

func TestPostSwitchVerificationFailureRevertsToPreviousRelease(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, &seqHealth{errs: []error{nil, errors.New("live check failed")}}, sw)

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)
	_ = st.CreateRelease(ctx, &models.Release{ID: "rel-old", ProjectID: "p1", IsActive: true, CreatedAt: time.Now().UTC()})

	processed, err := w.ProcessOnce(ctx)
	if !processed || err == nil {
		t.Fatalf("expected processed=true and verification error, got processed=%v err=%v", processed, err)
	}
	if !sw.reverted {
		t.Fatal("expected traffic to revert to the previous release")
	}
	if sw.cleared {
		t.Fatal("must not clear traffic when a previous release exists")
	}
	active, err := st.GetActiveRelease(ctx, proj.ID)
	if err != nil || active.ID != "rel-old" {
		t.Fatalf("expected rel-old to stay active, got %+v err=%v", active, err)
	}
}

func TestPostSwitchVerificationFailureClearsFirstRelease(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, &seqHealth{errs: []error{nil, errors.New("live check failed")}}, sw)

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err == nil {
		t.Fatalf("expected processed=true and verification error, got processed=%v err=%v", processed, err)
	}
	if sw.reverted {
		t.Fatal("must not revert when there is no previous release")
	}
	if !sw.cleared {
		t.Fatal("expected first-release traffic to be cleared after verification failure")
	}
}
