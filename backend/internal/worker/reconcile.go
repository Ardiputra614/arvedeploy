package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// reconcileParallel is how many projects are brought back at the same time.
const reconcileParallel = 4

// siteChecker is implemented by the traffic switcher that writes nginx sites.
type siteChecker interface {
	SitesMissing(ctx context.Context, project *models.Project) (bool, error)
}

// ReconcileActive makes sure every project's active release is running and
// that traffic points at it. It runs at worker start and periodically
// afterwards, next to deployments. Projects do not wait for each other: one
// that hangs or keeps failing its health check only holds up itself. A project
// with a deployment in progress is left to that deployment.
// It returns the number of releases that had to be (re)started.
func (w *Worker) ReconcileActive(ctx context.Context) (int, error) {
	projects, err := w.Store.ListProjects(ctx)
	if err != nil {
		return 0, err
	}
	var (
		mu        sync.Mutex
		restarted int
		errs      []error
		wg        sync.WaitGroup
		slots     = make(chan struct{}, reconcileParallel)
	)
	for i := range projects {
		proj := &projects[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			unlock, ok := w.tryLockProject(proj.ID)
			if !ok {
				return
			}
			defer unlock()
			started, err := w.reconcileProject(ctx, proj)
			mu.Lock()
			defer mu.Unlock()
			if started {
				restarted++
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", proj.ID, err))
			}
		}()
	}
	wg.Wait()
	return restarted, errors.Join(errs...)
}

func (w *Worker) reconcileProject(ctx context.Context, proj *models.Project) (started bool, err error) {
	if proj.Status == "archived" {
		return false, nil
	}
	rel, err := w.Store.GetActiveRelease(ctx, proj.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if proj.Preset.IsNative() && proj.Status != "paused" && !w.Runtime.IsProcessRunning(proj.ID, rel.ID) {
		if err := w.restartActive(ctx, proj, rel); err != nil {
			return false, err
		}
		return true, nil
	}
	if proj.Preset.IsNative() && proj.Status != "paused" {
		if err := w.Runtime.RememberForBoot(proj.ID, rel.ID, rel.ArtifactPath); err != nil && w.Logger != nil {
			w.Logger.Warn("record app for the next boot", "project", proj.ID, "error", err)
		}
	}
	// A site that was set aside because it kept nginx from working comes back
	// as soon as it can, without HTTPS if its certificate is gone.
	sites, ok := w.Switcher.(siteChecker)
	if !ok {
		return false, nil
	}
	missing, err := sites.SitesMissing(ctx, proj)
	if err != nil || !missing {
		return false, err
	}
	unlock, err := w.Store.LockProjectTraffic(ctx, proj.ID)
	if err != nil {
		return false, fmt.Errorf("lock project traffic: %w", err)
	}
	defer unlock()
	if rel, err = w.Store.GetActiveRelease(ctx, proj.ID); err != nil {
		return false, err
	}
	if err := w.Switcher.Switch(ctx, proj, rel); err != nil {
		return false, fmt.Errorf("restore site: %w", err)
	}
	return false, nil
}

// lockProject keeps a deployment and ReconcileActive off the same project.
func (w *Worker) lockProject(projectID string) (unlock func()) {
	m, _ := w.busy.LoadOrStore(projectID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (w *Worker) tryLockProject(projectID string) (unlock func(), ok bool) {
	m, _ := w.busy.LoadOrStore(projectID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	return mu.Unlock, mu.TryLock()
}

func (w *Worker) restartActive(ctx context.Context, proj *models.Project, rel *models.Release) error {
	entrypoint := runtime.ParseManifestEntrypoint(rel.ManifestJSON)
	if entrypoint == "" {
		detected, err := runtime.DetectEntrypoint(rel.ArtifactPath)
		if err != nil {
			return fmt.Errorf("detect entrypoint: %w", err)
		}
		entrypoint = detected
	}
	env, err := w.runtimeEnv(ctx, proj.ID)
	if err != nil {
		return fmt.Errorf("load runtime environment: %w", err)
	}
	state, err := w.Runtime.EnsureProcess(ctx, proj.ID, rel.ID, rel.ArtifactPath, entrypoint, env)
	if err != nil {
		return fmt.Errorf("start active release: %w", err)
	}
	if state.Port != rel.Port {
		rel.Port = state.Port
		if err := w.Store.UpdateRelease(ctx, rel); err != nil {
			return fmt.Errorf("persist release port: %w", err)
		}
	}
	if w.Health != nil {
		if err := w.Health.Check(ctx, proj, rel); err != nil {
			return fmt.Errorf("restarted release is unhealthy: %w", err)
		}
	}
	// A rollback or deploy may have changed the active release while this
	// restart was in flight. Re-check before touching traffic, otherwise this
	// restart would point nginx back at the old release after it was stopped.
	unlock, err := w.Store.LockProjectTraffic(ctx, proj.ID)
	if err != nil {
		return fmt.Errorf("lock project traffic: %w", err)
	}
	defer unlock()
	current, err := w.Store.GetActiveRelease(ctx, proj.ID)
	if err != nil {
		return fmt.Errorf("check active release: %w", err)
	}
	if current.ID != rel.ID {
		if err := w.Runtime.StopReleaseProcess(proj.ID, rel.ID); err != nil && w.Logger != nil {
			w.Logger.Warn("stop superseded restart", "project", proj.ID, "release", rel.ID, "error", err)
		}
		return nil
	}
	// Always re-apply traffic: the port may have changed, and nginx config may
	// be missing after a restore.
	if err := w.Switcher.Switch(ctx, proj, rel); err != nil {
		return fmt.Errorf("re-apply traffic: %w", err)
	}
	if w.Logger != nil {
		w.Logger.Info("restarted active release", "project", proj.ID, "release", rel.ID, "port", state.Port)
	}
	return nil
}
