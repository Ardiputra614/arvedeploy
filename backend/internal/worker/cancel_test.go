package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/build"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// blockingBuilder leaves a partial build in staging and then waits until its
// context ends, like a long `npm run build` that is stopped.
type blockingBuilder struct {
	releasesDir string
	started     chan struct{}
}

func (b *blockingBuilder) ResolveCommit(context.Context, *models.Project) (string, error) {
	return testCommitSHA, nil
}

func (b *blockingBuilder) Build(ctx context.Context, project *models.Project, sha string) (*build.Result, error) {
	if err := os.MkdirAll(filepath.Join(b.releasesDir, project.ID, "staging", sha, "partial"), 0o750); err != nil {
		return nil, err
	}
	close(b.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func sourceProject() *models.Project {
	return &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active", RepoFullName: "acme/web", Branch: "main"}
}

func TestStopQueuedDeploymentNeverRuns(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"}
	seedDeployment(t, st, proj, &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()})
	stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)

	res, err := st.CancelDeployment(ctx, "dep-1")
	if err != nil || res != store.CancelDone {
		t.Fatalf("CancelDeployment = %q, %v; want %q", res, err, store.CancelDone)
	}
	processed, err := w.ProcessOnce(ctx)
	if processed || err != nil {
		t.Fatalf("a stopped queued deployment must not run, got processed=%v err=%v", processed, err)
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusCancelled || got.FinishedAt == nil {
		t.Fatalf("expected CANCELLED with finish time, got %s %v", got.Status, got.FinishedAt)
	}
	if sw.switched {
		t.Fatal("traffic must not switch")
	}
	if _, err := st.CancelDeployment(ctx, "dep-1"); !errors.Is(err, store.ErrNotCancellable) {
		t.Fatalf("stopping a finished deployment should be refused, got %v", err)
	}
}

func TestStopDuringBuildCancelsAndKeepsActiveRelease(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	w.CancelPollInterval = 10 * time.Millisecond
	builder := &blockingBuilder{releasesDir: releasesDir, started: make(chan struct{})}
	w.Builder = builder

	proj := sourceProject()
	seedDeployment(t, st, proj, &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: "manual-trigger", TriggerType: "manual", Status: models.StatusQueued, StartedAt: time.Now().UTC()})
	_ = st.CreateRelease(ctx, &models.Release{ID: "rel-old", ProjectID: "p1", IsActive: true, CreatedAt: time.Now().UTC()})

	type result struct {
		processed bool
		err       error
	}
	done := make(chan result, 1)
	go func() {
		p, err := w.ProcessOnce(ctx)
		done <- result{p, err}
	}()
	select {
	case <-builder.started:
	case <-time.After(5 * time.Second):
		t.Fatal("build never started")
	}
	res, err := st.CancelDeployment(ctx, "dep-1")
	if err != nil || res != store.CancelRequested {
		t.Fatalf("CancelDeployment = %q, %v; want %q", res, err, store.CancelRequested)
	}
	var r result
	select {
	case r = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop the build")
	}
	if !r.processed || r.err != nil {
		t.Fatalf("expected processed=true and no error, got %v %v", r.processed, r.err)
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusCancelled || got.ErrorMessage != store.CancelledByUserMessage {
		t.Fatalf("expected CANCELLED by user, got %s %q", got.Status, got.ErrorMessage)
	}
	if sw.switched {
		t.Fatal("traffic must not switch for a stopped deployment")
	}
	active, err := st.GetActiveRelease(ctx, "p1")
	if err != nil || active.ID != "rel-old" {
		t.Fatalf("active release must stay rel-old, got %+v err=%v", active, err)
	}
	if _, err := os.Stat(filepath.Join(releasesDir, "p1", "staging", testCommitSHA)); !os.IsNotExist(err) {
		t.Fatalf("staging of the stopped build should be removed, stat err=%v", err)
	}
	// The job is finished, so the project's next deployment can run at once.
	seedNext(t, st)
	if job, err := st.AcquireNextJob(ctx, "w1"); err != nil || job.DeploymentID != "dep-2" {
		t.Fatalf("next deployment should be runnable, got %+v err=%v", job, err)
	}
}

// stopDuringHealth asks to stop the deployment while its health check runs,
// after the last poll: the check right before the traffic switch must catch it.
type stopDuringHealth struct {
	st  *store.MemoryStore
	dep string
}

func (h stopDuringHealth) Check(ctx context.Context, _ *models.Project, _ *models.Release) error {
	_, err := h.st.CancelDeployment(ctx, h.dep)
	return err
}

func TestStopBeforeTrafficSwitchIsHonoured(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, nil, sw)
	w.CancelPollInterval = time.Hour
	w.Health = stopDuringHealth{st: st, dep: "dep-1"}
	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"}
	seedDeployment(t, st, proj, &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()})
	stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)

	processed, err := w.ProcessOnce(ctx)
	if !processed || err != nil {
		t.Fatalf("expected processed=true and no error, got %v %v", processed, err)
	}
	if sw.switched {
		t.Fatal("traffic must not switch after a stop request")
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusCancelled {
		t.Fatalf("expected CANCELLED, got %s", got.Status)
	}
	// An uploaded artifact (no repository) is kept so it can be deployed again.
	if _, err := os.Stat(filepath.Join(releasesDir, "p1", "staging", testCommitSHA)); err != nil {
		t.Fatalf("staging of an uploaded artifact must be kept: %v", err)
	}
}

func TestWorkerShutdownMidBuildEndsDeploymentAndFreesQueue(t *testing.T) {
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, mockHealth{}, sw)
	builder := &blockingBuilder{releasesDir: releasesDir, started: make(chan struct{})}
	w.Builder = builder
	seedDeployment(t, st, sourceProject(), &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: "manual-trigger", TriggerType: "manual", Status: models.StatusQueued, StartedAt: time.Now().UTC()})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := w.ProcessOnce(ctx)
		done <- err
	}()
	<-builder.started
	cancel() // SIGTERM from `arvedeploy update` restarting the worker
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not return after shutdown")
	}
	bg := context.Background()
	got, _ := st.GetDeployment(bg, "dep-1")
	if got.Status != models.StatusFailed || !strings.Contains(got.ErrorMessage, "worker stopped") {
		t.Fatalf("expected FAILED explaining the worker stop, got %s %q", got.Status, got.ErrorMessage)
	}
	seedNext(t, st)
	if job, err := st.AcquireNextJob(bg, "w1"); err != nil || job.DeploymentID != "dep-2" {
		t.Fatalf("queue must not stay blocked, got %+v err=%v", job, err)
	}
}

func TestRecoverOrphanedJobsAfterRestart(t *testing.T) {
	ctx := context.Background()
	w, st, _ := newTestWorker(t, mockHealth{}, &mockSwitcher{})
	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"}
	seedDeployment(t, st, proj, &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: "manual-trigger", Status: models.StatusQueued, StartedAt: time.Now().UTC()})
	// The old process took the job, got to STARTING and was killed.
	if _, err := st.AcquireNextJob(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	dep, _ := st.GetDeployment(ctx, "dep-1")
	dep.Status = models.StatusStarting
	_ = st.UpdateDeployment(ctx, dep)
	seedNext(t, st)
	if _, err := st.AcquireNextJob(ctx, w.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the orphaned lease should block the queue before recovery, got %v", err)
	}

	n, err := w.RecoverOrphanedJobs(ctx)
	if err != nil || n != 1 {
		t.Fatalf("RecoverOrphanedJobs = %d, %v; want 1", n, err)
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusFailed || got.ErrorMessage != workerStoppedReason {
		t.Fatalf("expected FAILED with the restart reason, got %s %q", got.Status, got.ErrorMessage)
	}
	if job, err := st.AcquireNextJob(ctx, w.ID); err != nil || job.DeploymentID != "dep-2" {
		t.Fatalf("queued deployment should run right after recovery, got %+v err=%v", job, err)
	}
}

func TestRecoverOrphanedJobHonoursStopRequest(t *testing.T) {
	ctx := context.Background()
	w, st, _ := newTestWorker(t, mockHealth{}, &mockSwitcher{})
	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "active"}
	seedDeployment(t, st, proj, &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: "manual-trigger", Status: models.StatusQueued, StartedAt: time.Now().UTC()})
	if _, err := st.AcquireNextJob(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if res, err := st.CancelDeployment(ctx, "dep-1"); err != nil || res != store.CancelRequested {
		t.Fatalf("CancelDeployment = %q, %v", res, err)
	}
	if n, err := w.RecoverOrphanedJobs(ctx); err != nil || n != 1 {
		t.Fatalf("RecoverOrphanedJobs = %d, %v", n, err)
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusCancelled {
		t.Fatalf("expected CANCELLED, got %s", got.Status)
	}
}

func seedNext(t *testing.T, st *store.MemoryStore) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateDeployment(ctx, &models.Deployment{ID: "dep-2", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := st.EnqueueJob(ctx, &models.Job{ID: "job-dep-2", ProjectID: "p1", DeploymentID: "dep-2", Status: "pending", CreatedAt: time.Now().UTC().Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
}

// waitForCtx is a health check that hangs, like an app that never answers.
type waitForCtx struct{ started chan struct{} }

func (h waitForCtx) Check(ctx context.Context, _ *models.Project, _ *models.Release) error {
	close(h.started)
	<-ctx.Done()
	return ctx.Err()
}

func TestStopDuringHealthCheckStopsCandidateProcess(t *testing.T) {
	ctx := context.Background()
	sw := &mockSwitcher{}
	w, st, releasesDir := newTestWorker(t, nil, sw)
	w.Runtime.DryRun = false
	w.CancelPollInterval = 10 * time.Millisecond
	health := waitForCtx{started: make(chan struct{})}
	w.Health = health

	proj := &models.Project{ID: "p1", Name: "Go", Slug: "go", Preset: models.PresetGoBinary, Status: "ready", HealthCheckPath: "/health"}
	seedDeployment(t, st, proj, &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()})
	stageExecutableArtifact(t, releasesDir, proj.ID, testCommitSHA)

	done := make(chan error, 1)
	go func() {
		_, err := w.ProcessOnce(ctx)
		done <- err
	}()
	<-health.started
	if _, err := st.CancelDeployment(ctx, "dep-1"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not stop the health check")
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusCancelled || got.ReleaseID == "" {
		t.Fatalf("expected CANCELLED with a candidate release, got %s %q", got.Status, got.ReleaseID)
	}
	if w.Runtime.IsProcessRunning(proj.ID, got.ReleaseID) {
		if state, err := w.Runtime.LoadProcessState(proj.ID, got.ReleaseID); err == nil {
			_ = w.Runtime.StopProcess(state)
		}
		t.Fatal("candidate process must be stopped when the deployment is stopped")
	}
	if sw.switched {
		t.Fatal("traffic must not switch")
	}
}
