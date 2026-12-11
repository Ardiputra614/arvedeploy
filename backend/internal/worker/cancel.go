package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/artifact"
	"github.com/arvedeploy/arvedeploy/internal/build"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// errCancelledByUser ends a pipeline that a user stopped from the dashboard.
var errCancelledByUser = errors.New(store.CancelledByUserMessage)

// workerStoppedReason explains a deployment that ended because the worker
// process stopped under it (an ARVEDEPLOY update, a restart or a reboot).
const workerStoppedReason = "ARVEDEPLOY worker stopped during this deployment (update, restart or reboot); deploy again"

func isTerminal(status models.DeploymentStatus) bool {
	switch status {
	case models.StatusSuccess, models.StatusFailed, models.StatusCancelled, models.StatusRolledBack, models.StatusSuperseded:
		return true
	}
	return false
}

func (w *Worker) cancelPollInterval() time.Duration {
	if w.CancelPollInterval > 0 {
		return w.CancelPollInterval
	}
	return 2 * time.Second
}

// watchCancel polls for a user's stop request while the deployment runs and
// cancels ctx with errCancelledByUser when one arrives. The returned function
// stops watching, checks once more, and reports whether the deployment was
// stopped. It is safe to call more than once.
func (w *Worker) watchCancel(ctx context.Context, deploymentID string, cancel context.CancelCauseFunc) func() bool {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(w.cancelPollInterval())
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if requested, err := w.Store.DeploymentCancelRequested(ctx, deploymentID); err == nil && requested {
					cancel(errCancelledByUser)
					return
				}
			}
		}
	}()
	var once sync.Once
	return func() bool {
		once.Do(func() {
			close(done)
			<-finished
			if ctx.Err() != nil {
				return
			}
			if requested, err := w.Store.DeploymentCancelRequested(ctx, deploymentID); err == nil && requested {
				cancel(errCancelledByUser)
			}
		})
		return errors.Is(context.Cause(ctx), errCancelledByUser)
	}
}

// markCancelled records a deployment the user stopped and removes the build it
// left in staging, so the next deploy of that commit builds fresh. Artifacts
// uploaded through the API are kept, since they cannot be rebuilt. The
// active release is not touched.
func (w *Worker) markCancelled(ctx context.Context, proj *models.Project, dep *models.Deployment) {
	now := time.Now().UTC()
	dep.Status = models.StatusCancelled
	dep.ErrorMessage = store.CancelledByUserMessage
	dep.FinishedAt = &now
	_ = w.Store.UpdateDeployment(ctx, dep)
	msg := "Deployment stopped by user; the active release keeps serving traffic"
	if w.Runtime != nil && proj.RepoFullName != "" && build.ValidateCommitSHA(dep.CommitSHA) == nil {
		stagingDir := filepath.Join(w.Runtime.ReleasesDir, proj.ID, "staging", dep.CommitSHA)
		if _, err := os.Stat(filepath.Join(stagingDir, artifact.UploadedMarker)); errors.Is(err, os.ErrNotExist) {
			if err := w.Runtime.CleanupStaging(proj.ID, dep.CommitSHA); err != nil {
				msg += "; staging cleanup failed: " + err.Error()
			}
		}
	}
	_ = w.Store.AppendDeploymentLog(ctx, &models.DeploymentLog{
		DeploymentID: dep.ID,
		Level:        "warn",
		Message:      msg,
		CreatedAt:    now,
	})
}

// RecoverOrphanedJobs ends the deployments this worker was running when its
// process stopped, so they do not hold the project's queue until their lease
// expires. Call it once at startup, before processing jobs.
func (w *Worker) RecoverOrphanedJobs(ctx context.Context) (int, error) {
	ids, err := w.Store.RecoverOrphanedJobs(ctx, w.ID, workerStoppedReason)
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	for _, id := range ids {
		dep, err := w.Store.GetDeployment(ctx, id)
		if err != nil {
			continue
		}
		msg := dep.ErrorMessage
		if dep.Status == models.StatusCancelled {
			msg = "Deployment stopped by user while the worker restarted; the active release keeps serving traffic"
			if proj, err := w.Store.GetProject(ctx, dep.ProjectID); err == nil {
				w.markCancelled(ctx, proj, dep)
				continue
			}
		}
		_ = w.Store.AppendDeploymentLog(ctx, &models.DeploymentLog{
			DeploymentID: dep.ID,
			Level:        "error",
			Message:      msg,
			CreatedAt:    now,
		})
		_ = w.Store.AddNotification(ctx, &models.Notification{
			ID:        fmt.Sprintf("notif-%d", time.Now().UTC().UnixNano()),
			ProjectID: dep.ProjectID,
			Severity:  "warning",
			Title:     "Deployment interrupted",
			Message:   msg,
			CreatedAt: now,
		})
	}
	return len(ids), nil
}
