package worker

import (
	"context"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

type siteSwitcher struct {
	mockSwitcher
	missing map[string]bool
	applied []string
}

func (s *siteSwitcher) SitesMissing(_ context.Context, p *models.Project) (bool, error) {
	return s.missing[p.ID], nil
}

func (s *siteSwitcher) Switch(_ context.Context, p *models.Project, _ *models.Release) error {
	s.applied = append(s.applied, p.ID)
	return nil
}

// A site that was set aside comes back, and a project that is being deployed
// is left alone without holding up the others.
func TestReconcileRestoresSitesAndSkipsBusyProjects(t *testing.T) {
	ctx := context.Background()
	sw := &siteSwitcher{missing: map[string]bool{"p1": true, "p3": true}}
	w, st, _ := newTestWorker(t, mockHealth{}, sw)
	for _, id := range []string{"p1", "p2", "p3"} {
		if err := st.CreateProject(ctx, &models.Project{ID: id, Slug: id, Preset: models.PresetReactStatic, Status: "active"}); err != nil {
			t.Fatal(err)
		}
		_ = st.CreateRelease(ctx, &models.Release{ID: "rel-" + id, ProjectID: id, IsActive: true, CreatedAt: time.Now().UTC()})
		if err := st.SetActiveRelease(ctx, id, "rel-"+id); err != nil {
			t.Fatal(err)
		}
	}
	unlock := w.lockProject("p3")
	if _, err := w.ReconcileActive(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sw.applied) != 1 || sw.applied[0] != "p1" {
		t.Fatalf("applied %v, want only p1", sw.applied)
	}
	unlock()
	sw.applied, sw.missing["p1"] = nil, false
	if _, err := w.ReconcileActive(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sw.applied) != 1 || sw.applied[0] != "p3" {
		t.Fatalf("applied %v, want only p3", sw.applied)
	}
}
