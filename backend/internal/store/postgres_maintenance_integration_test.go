package store

import "testing"

func TestPostgresProjectMaintenance(t *testing.T) {
	s, ctx, _ := newTestStore(t)
	applyMigrations(t, ctx, s.pool, 1, 0)
	// The installer re-runs every migration; 012 must be idempotent.
	applyMigrations(t, ctx, s.pool, 12, 12)
	proj := seedProject(t, ctx, s, "proj_maint", "web-maint")
	if err := s.SetProjectMaintenance(ctx, proj.ID, true); err != nil {
		t.Fatal(err)
	}
	// A stale copy saved by a deploy must not switch the page off.
	if err := s.UpdateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetProject(ctx, proj.ID)
	if err != nil || !got.Maintenance {
		t.Fatalf("maintenance lost: %+v %v", got, err)
	}
	list, err := s.ListProjects(ctx)
	if err != nil || len(list) != 1 || !list[0].Maintenance {
		t.Fatalf("list: %+v %v", list, err)
	}
}
