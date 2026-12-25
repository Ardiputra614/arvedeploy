package store

import "testing"

func TestPostgresProjectAutoDeploy(t *testing.T) {
	s, ctx, _ := newTestStore(t)
	applyMigrations(t, ctx, s.pool, 1, 0)
	// The installer re-runs every migration; 014 must be idempotent.
	applyMigrations(t, ctx, s.pool, 14, 14)
	proj := seedProject(t, ctx, s, "proj_auto", "web-auto")
	if !proj.AutoDeploy {
		t.Fatal("a new project must auto deploy")
	}
	if err := s.SetProjectAutoDeploy(ctx, proj.ID, false); err != nil {
		t.Fatal(err)
	}
	// A stale copy saved by a deploy must not switch it back on.
	if err := s.UpdateProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetProject(ctx, proj.ID)
	if err != nil || got.AutoDeploy {
		t.Fatalf("auto deploy not saved: %+v %v", got, err)
	}
	list, err := s.ListProjects(ctx)
	if err != nil || len(list) != 1 || list[0].AutoDeploy {
		t.Fatalf("list: %+v %v", list, err)
	}
}
