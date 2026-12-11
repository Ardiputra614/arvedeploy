package worker

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// phaseStore records every phase the worker reports, in order.
type phaseStore struct {
	*store.MemoryStore
	mu     sync.Mutex
	phases []string
}

func (p *phaseStore) SetDeploymentPhase(ctx context.Context, id, phase string) error {
	p.mu.Lock()
	p.phases = append(p.phases, phase)
	p.mu.Unlock()
	return p.MemoryStore.SetDeploymentPhase(ctx, id, phase)
}

func TestDeploymentReportsPhasesInOrder(t *testing.T) {
	ctx := context.Background()
	w, st, releasesDir := newTestWorker(t, mockHealth{}, &mockSwitcher{})
	ps := &phaseStore{MemoryStore: st}
	w.Store = ps
	w.Builder = &fakeBuilder{releasesDir: releasesDir}

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, TriggerType: "github_webhook", Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)

	if processed, err := w.ProcessOnce(ctx); !processed || err != nil {
		t.Fatalf("processed=%v err=%v", processed, err)
	}
	want := []string{models.PhasePrepare, models.PhaseCheckout, models.PhaseBuild, models.PhaseStart, models.PhaseHealthCheck, models.PhaseSwitch, models.PhaseVerify}
	if !reflect.DeepEqual(ps.phases, want) {
		t.Fatalf("phases = %v, want %v", ps.phases, want)
	}
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusSuccess || got.Phase != models.PhaseVerify {
		t.Fatalf("got %s at %q", got.Status, got.Phase)
	}
}

func TestFailedDeploymentKeepsFailingPhase(t *testing.T) {
	ctx := context.Background()
	w, st, releasesDir := newTestWorker(t, mockHealth{}, &mockSwitcher{})
	w.Builder = &fakeBuilder{releasesDir: releasesDir, buildErr: errors.New("npm run build failed")}

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, TriggerType: "github_webhook", Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)

	_, _ = w.ProcessOnce(ctx)
	got, _ := st.GetDeployment(ctx, "dep-1")
	if got.Status != models.StatusFailed || got.Phase != models.PhaseBuild {
		t.Fatalf("got %s at %q, want FAILED at build", got.Status, got.Phase)
	}
}

func TestReusedArtifactSkipsBuildPhases(t *testing.T) {
	ctx := context.Background()
	w, st, releasesDir := newTestWorker(t, mockHealth{}, &mockSwitcher{})
	ps := &phaseStore{MemoryStore: st}
	w.Store = ps

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "ready"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)

	if processed, err := w.ProcessOnce(ctx); !processed || err != nil {
		t.Fatalf("processed=%v err=%v", processed, err)
	}
	for _, p := range ps.phases {
		if p == models.PhaseCheckout || p == models.PhaseBuild {
			t.Fatalf("no build ran, but phases were %v", ps.phases)
		}
	}
}
