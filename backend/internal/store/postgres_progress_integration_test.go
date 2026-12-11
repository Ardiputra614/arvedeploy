package store

import (
	"errors"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func TestPostgresDeploymentProgress(t *testing.T) {
	s, ctx, _ := newTestStore(t)
	applyMigrations(t, ctx, s.pool, 1, 0)
	seedProject(t, ctx, s, "p1", "p1")
	seedProject(t, ctx, s, "p2", "p2")

	now := time.Now().UTC()
	deps := []*models.Deployment{
		{ID: "old", ProjectID: "p1", CommitSHA: "manual-trigger", Status: models.StatusSuccess, TriggerType: "manual", StartedAt: now.Add(-time.Hour)},
		{ID: "new", ProjectID: "p1", CommitSHA: "manual-trigger", Status: models.StatusQueued, TriggerType: "manual", StartedAt: now},
		{ID: "hook", ProjectID: "p2", CommitSHA: "0123456789012345678901234567890123456789", Status: models.StatusQueued, TriggerType: "github_webhook", CommitMessage: "Fix login page", StartedAt: now},
	}
	for _, d := range deps {
		if err := s.CreateDeployment(ctx, d); err != nil {
			t.Fatal(err)
		}
	}

	// The worker's status write records the resolved commit; a phase write
	// changes only the phase.
	d, _ := s.GetDeployment(ctx, "new")
	d.Status = models.StatusStarting
	d.CommitSHA = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	d.ArtifactDigest = "deadbeef"
	if err := s.UpdateDeployment(ctx, d); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeploymentPhase(ctx, "new", models.PhaseBuild); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeploymentPhase(ctx, "missing", models.PhaseBuild); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	got, _ := s.GetDeployment(ctx, "new")
	if got.Status != models.StatusStarting || got.Phase != models.PhaseBuild || got.CommitSHA != d.CommitSHA || got.ArtifactDigest != "deadbeef" {
		t.Fatalf("got %+v", got)
	}

	latest, err := s.LatestDeployments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byProject := map[string]models.Deployment{}
	for _, l := range latest {
		byProject[l.ProjectID] = l
	}
	if len(latest) != 2 || byProject["p1"].ID != "new" || byProject["p1"].Phase != models.PhaseBuild || byProject["p2"].CommitMessage != "Fix login page" {
		t.Fatalf("latest = %+v", latest)
	}
	list, _ := s.ListDeployments(ctx, "p2")
	if len(list) != 1 || list[0].CommitMessage != "Fix login page" {
		t.Fatalf("list = %+v", list)
	}
}
