package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

// GitHubBuildTimeout is how long a deployment waits for GitHub Actions to
// send its build. The workflow itself stops after 30 minutes; the rest covers
// waiting for a runner.
const GitHubBuildTimeout = 45 * time.Minute

const githubBuildTimeoutMessage = "Hasil build dari GitHub tidak datang dalam 45 menit. Buka tab Actions di repository: pastikan workflow ARVEDEPLOY terpasang dan berjalan, dan jatah menit Actions belum habis."

// ExpireGitHubBuilds fails deployments whose build never arrived, for example
// because the workflow is not installed or the account ran out of Actions
// minutes. The active release keeps serving.
func (w *Worker) ExpireGitHubBuilds(ctx context.Context) (int, error) {
	now := time.Now().UTC()
	expired, err := w.Store.ExpireWaitingBuilds(ctx, now.Add(-GitHubBuildTimeout), githubBuildTimeoutMessage)
	if err != nil {
		return 0, err
	}
	for _, dep := range expired {
		name := dep.ProjectID
		if p, err := w.Store.GetProject(ctx, dep.ProjectID); err == nil {
			name = p.Name
		}
		_ = w.Store.AppendDeploymentLog(ctx, &models.DeploymentLog{
			DeploymentID: dep.ID, Level: "error", Message: githubBuildTimeoutMessage, CreatedAt: now,
		})
		_ = w.Store.AddNotification(ctx, &models.Notification{
			ID:        "notif-" + dep.ID,
			ProjectID: dep.ProjectID,
			Severity:  "critical",
			Title:     fmt.Sprintf("Deployment failed for %s", name),
			Message:   githubBuildTimeoutMessage,
			CreatedAt: now,
		})
	}
	return len(expired), nil
}
