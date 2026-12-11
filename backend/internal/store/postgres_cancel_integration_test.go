package store

import (
	"errors"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func TestPostgresCancelAndRecoverOrphanedJobs(t *testing.T) {
	s, ctx, _ := newTestStore(t)
	applyMigrations(t, ctx, s.pool, 1, 0)
	seedProject(t, ctx, s, "p1", "p1")

	now := time.Now().UTC()
	for i, id := range []string{"dep1", "dep2", "dep3"} {
		if err := s.CreateDeployment(ctx, &models.Deployment{ID: id, ProjectID: "p1", CommitSHA: "manual-trigger", Status: models.StatusQueued, TriggerType: "manual", StartedAt: now}); err != nil {
			t.Fatal(err)
		}
		created := now.Add(time.Duration(i) * time.Second)
		if err := s.EnqueueJob(ctx, &models.Job{ID: "j-" + id, ProjectID: "p1", DeploymentID: id, Status: "pending", MaxAttempts: 3, CreatedAt: created, UpdatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}

	// dep1 runs and is orphaned by a worker restart; dep2 waits behind it.
	if j, err := s.AcquireNextJob(ctx, "worker-primary"); err != nil || j.DeploymentID != "dep1" {
		t.Fatalf("acquire = %+v err=%v", j, err)
	}
	dep1, _ := s.GetDeployment(ctx, "dep1")
	dep1.Status = models.StatusStarting
	if err := s.UpdateDeployment(ctx, dep1); err != nil {
		t.Fatal(err)
	}

	// Stopping the queued dep3 cancels it at once.
	if res, err := s.CancelDeployment(ctx, "dep3"); err != nil || res != CancelDone {
		t.Fatalf("cancel queued = %q, %v", res, err)
	}
	if got, _ := s.GetDeployment(ctx, "dep3"); got.Status != models.StatusCancelled || got.FinishedAt == nil {
		t.Fatalf("dep3 = %s, want CANCELLED", got.Status)
	}
	if _, err := s.CancelDeployment(ctx, "dep3"); !errors.Is(err, ErrNotCancellable) {
		t.Fatalf("second cancel = %v, want ErrNotCancellable", err)
	}
	if _, err := s.CancelDeployment(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing cancel = %v, want ErrNotFound", err)
	}

	// Stopping the running dep1 records a request for the worker.
	if res, err := s.CancelDeployment(ctx, "dep1"); err != nil || res != CancelRequested {
		t.Fatalf("cancel running = %q, %v", res, err)
	}
	if ok, err := s.DeploymentCancelRequested(ctx, "dep1"); err != nil || !ok {
		t.Fatalf("cancel requested = %v, %v", ok, err)
	}
	if ok, err := s.DeploymentCancelRequested(ctx, "dep2"); err != nil || ok {
		t.Fatalf("dep2 cancel requested = %v, %v", ok, err)
	}
	// The worker's own status write must not clear the request.
	dep1.Status = models.StatusHealthCheck
	if err := s.UpdateDeployment(ctx, dep1); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.DeploymentCancelRequested(ctx, "dep1"); !ok {
		t.Fatal("UpdateDeployment cleared the stop request")
	}

	if _, err := s.AcquireNextJob(ctx, "worker-primary"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("dep2 must wait while dep1 holds its lease, got %v", err)
	}
	ended, err := s.RecoverOrphanedJobs(ctx, "worker-primary", "worker stopped")
	if err != nil || len(ended) != 1 || ended[0] != "dep1" {
		t.Fatalf("recover = %v, %v", ended, err)
	}
	if got, _ := s.GetDeployment(ctx, "dep1"); got.Status != models.StatusCancelled || got.ErrorMessage != CancelledByUserMessage {
		t.Fatalf("dep1 = %s %q, want CANCELLED by user", got.Status, got.ErrorMessage)
	}
	j, err := s.AcquireNextJob(ctx, "worker-primary")
	if err != nil || j.DeploymentID != "dep2" {
		t.Fatalf("dep2 should run after recovery, got %+v err=%v", j, err)
	}

	// A restart without a stop request fails the orphaned deployment.
	ended, err = s.RecoverOrphanedJobs(ctx, "worker-primary", "worker stopped")
	if err != nil || len(ended) != 1 {
		t.Fatalf("recover dep2 = %v, %v", ended, err)
	}
	if got, _ := s.GetDeployment(ctx, "dep2"); got.Status != models.StatusFailed || got.ErrorMessage != "worker stopped" {
		t.Fatalf("dep2 = %s %q, want FAILED", got.Status, got.ErrorMessage)
	}
	if ended, err := s.RecoverOrphanedJobs(ctx, "worker-primary", "worker stopped"); err != nil || len(ended) != 0 {
		t.Fatalf("nothing left to recover, got %v %v", ended, err)
	}
}
