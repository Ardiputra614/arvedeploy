package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// RemoveProjectFiles deletes everything ARVEDEPLOY keeps for a project under
// the releases tree: releases, staging, runtime env files, process state, logs
// and the static "current" link. Stop the project's processes first.
func (m *Manager) RemoveProjectFiles(projectID string) error {
	if !safePathSegment(projectID) || strings.TrimSpace(m.ReleasesDir) == "" {
		return errors.New("invalid project id")
	}
	dir := filepath.Join(m.ReleasesDir, projectID)
	if !pathWithin(m.ReleasesDir, dir) || filepath.Clean(dir) == filepath.Clean(m.ReleasesDir) {
		return errors.New("invalid project path")
	}
	// Directories may be read-only for the owner (static releases); make
	// them writable so their entries can be removed.
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o750)
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove project files: %w", err)
	}
	return nil
}

// PurgeProjectData removes the project's persistent app data and cache
// (/var/lib/arvedeploy/apps/<key>, /var/cache/arvedeploy/apps/<key>) and its
// group, through the root runtime helper. It cannot be undone.
func (m *Manager) PurgeProjectData(ctx context.Context, projectID string) error {
	if !safePathSegment(projectID) {
		return errors.New("invalid project id")
	}
	if !m.systemdMode() {
		// Process mode keeps no per-project data outside the releases tree.
		return nil
	}
	bin := m.RuntimeBin
	if bin == "" {
		bin = "/usr/local/sbin/arvedeploy-runtime"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var cmd *exec.Cmd
	if m.RunSudo {
		cmd = exec.CommandContext(ctx, "sudo", "-n", bin, "purge", projectID) //nolint:gosec // fixed helper path
	} else {
		cmd = exec.CommandContext(ctx, bin, "purge", projectID) //nolint:gosec // fixed helper path
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("purge project data: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// StopProjectProcesses stops every process the project has state for, also
// for releases whose records are already gone (pruned or failed deploys).
func (m *Manager) StopProjectProcesses(projectID string) error {
	if !safePathSegment(projectID) {
		return errors.New("invalid project id")
	}
	entries, err := os.ReadDir(filepath.Join(m.ReleasesDir, projectID, "runtime"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		releaseID := strings.TrimSuffix(name, ".json")
		if !safePathSegment(releaseID) {
			continue
		}
		if err := m.StopReleaseProcess(projectID, releaseID); err != nil {
			return fmt.Errorf("stop release %s: %w", releaseID, err)
		}
	}
	return nil
}
