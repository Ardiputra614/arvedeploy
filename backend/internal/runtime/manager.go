package runtime

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

type Manager struct {
	ReleasesDir string
	DryRun      bool // true in unit tests or non-systemd environments
	// Mode is "process" (detached process group) or "systemd" (transient unit
	// with sandboxing and cgroup limits). Empty behaves like "process".
	Mode string
	// RuntimeBin is the privileged helper used in systemd mode.
	RuntimeBin string
	// RunSudo prefixes helper calls with `sudo -n` (the worker is unprivileged).
	RunSudo bool

	portMu   sync.Mutex
	reserved map[int]time.Time
}

// MaterializeRelease copies the validated staged artifact for commitSHA into a
// new immutable release directory. The copy is built in a temporary directory
// and renamed into place so a partial copy is never treated as a release.
func (m *Manager) MaterializeRelease(projectID, commitSHA, releaseID string) (string, error) {
	if !safePathSegment(projectID) {
		return "", errors.New("invalid project id")
	}
	if !isHexSHA(commitSHA) {
		return "", errors.New("invalid commit sha")
	}
	if !safePathSegment(releaseID) {
		return "", errors.New("invalid release id")
	}

	stagingDir := filepath.Join(m.ReleasesDir, projectID, "staging", commitSHA, "unpacked")
	info, err := os.Stat(stagingDir)
	if err != nil {
		return "", fmt.Errorf("staged artifact not found: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("staged artifact is not a directory")
	}

	releasesRoot := filepath.Join(m.ReleasesDir, projectID, "releases")
	if err := os.MkdirAll(releasesRoot, 0o750); err != nil {
		return "", fmt.Errorf("create releases dir: %w", err)
	}
	destDir := filepath.Join(releasesRoot, releaseID)
	if !pathWithin(releasesRoot, destDir) {
		return "", errors.New("invalid release path")
	}

	tmpDir, err := os.MkdirTemp(releasesRoot, ".materialize-*")
	if err != nil {
		return "", fmt.Errorf("create temp release dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	if err := copyTree(stagingDir, tmpDir); err != nil {
		return "", err
	}
	if err := os.RemoveAll(destDir); err != nil {
		return "", fmt.Errorf("clear old release dir: %w", err)
	}
	if err := os.Rename(tmpDir, destDir); err != nil {
		return "", fmt.Errorf("publish release dir: %w", err)
	}
	return destDir, nil
}

// CleanupStaging removes the uploaded staging tree after a release has been
// materialized successfully. It never touches published release directories.
func (m *Manager) CleanupStaging(projectID, commitSHA string) error {
	if !safePathSegment(projectID) || !isHexSHA(commitSHA) {
		return errors.New("invalid staging path")
	}
	return os.RemoveAll(filepath.Join(m.ReleasesDir, projectID, "staging", commitSHA))
}

func copyTree(srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstRoot, rel)
		if !pathWithin(dstRoot, target) {
			return errors.New("artifact path escapes release directory")
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("artifact contains symlink: %s", rel)
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("artifact contains non-regular file: %s", rel)
		}
		return copyFile(path, target, info.Mode().Perm())
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func safePathSegment(v string) bool {
	return v != "" && v != "." && v != ".." &&
		!strings.ContainsAny(v, `/\`) && !strings.ContainsRune(v, 0)
}

func isHexSHA(v string) bool {
	if len(v) != 40 {
		return false
	}
	for _, r := range v {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func pathWithin(root, target string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// PrepareStaticRelease makes a static release readable by the nginx worker.
// Static build output is public web content, so it is world-readable; the
// project's runtime and log directories stay private. Native releases use the
// privileged runtime helper and a per-project group instead.
func (m *Manager) PrepareStaticRelease(projectID, releaseDir string) error {
	if !safePathSegment(projectID) {
		return errors.New("invalid project id")
	}
	if !pathWithin(m.ReleasesDir, releaseDir) {
		return errors.New("release path escapes releases directory")
	}
	info, err := os.Stat(releaseDir)
	if err != nil {
		return fmt.Errorf("release directory not found: %w", err)
	}
	if !info.IsDir() {
		return errors.New("release path is not a directory")
	}
	// Ancestors only need traversal, not listing, so nginx can reach the
	// project directory without exposing other tenants.
	for _, dir := range []string{m.ReleasesDir, filepath.Dir(m.ReleasesDir)} {
		if fi, statErr := os.Stat(dir); statErr == nil {
			_ = os.Chmod(dir, fi.Mode().Perm()|0o011)
		}
	}
	if err := os.Chmod(filepath.Join(m.ReleasesDir, projectID), 0o751); err != nil {
		return fmt.Errorf("set project directory mode: %w", err)
	}
	// The releases directory between the project and the release must be
	// traversable (not listable) too, or nginx gets EACCES on every file.
	if err := os.Chmod(filepath.Join(m.ReleasesDir, projectID, "releases"), 0o711); err != nil {
		return fmt.Errorf("set releases directory mode: %w", err)
	}
	return filepath.WalkDir(releaseDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("static release contains symlink: %s", path)
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(path, 0o755)
		}
		mode := os.FileMode(0o644)
		if fi.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		return os.Chmod(path, mode)
	})
}

// SwitchStaticSymlink atomically updates the `current` symlink for static releases.
func (m *Manager) SwitchStaticSymlink(projectID, releaseDir string) (prevTarget string, err error) {
	if !safePathSegment(projectID) {
		return "", errors.New("invalid project id")
	}
	if !pathWithin(m.ReleasesDir, releaseDir) {
		return "", errors.New("release path escapes releases directory")
	}
	if filepath.Clean(releaseDir) == filepath.Clean(m.ReleasesDir) {
		return "", errors.New("release path must be a release directory")
	}
	info, err := os.Stat(releaseDir)
	if err != nil {
		return "", fmt.Errorf("release directory not found: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("release path is not a directory")
	}
	if err := m.PrepareStaticRelease(projectID, releaseDir); err != nil {
		return "", err
	}
	projReleaseRoot := filepath.Join(m.ReleasesDir, projectID)
	if err := os.MkdirAll(projReleaseRoot, 0o750); err != nil {
		return "", err
	}
	currentLink := filepath.Join(projReleaseRoot, "current")
	if existing, err := os.Readlink(currentLink); err == nil {
		prevTarget = existing
	}

	tmpLink := filepath.Join(projReleaseRoot, "current.tmp")
	_ = os.Remove(tmpLink)
	if err := os.Symlink(releaseDir, tmpLink); err != nil {
		return prevTarget, fmt.Errorf("create temp symlink: %w", err)
	}
	if err := os.Rename(tmpLink, currentLink); err != nil {
		_ = os.Remove(tmpLink)
		return prevTarget, fmt.Errorf("atomic symlink rename: %w", err)
	}
	return prevTarget, nil
}

// ClearStaticSymlink removes the `current` symlink for a project. It is used
// when the first deployment of a project fails after the symlink was switched
// and there is no previous release to revert to.
func (m *Manager) ClearStaticSymlink(projectID string) error {
	if !safePathSegment(projectID) {
		return errors.New("invalid project id")
	}
	currentLink := filepath.Join(m.ReleasesDir, projectID, "current")
	info, err := os.Lstat(currentLink)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return errors.New("current path is not a symlink")
	}
	return os.Remove(currentLink)
}

// appKey is the deterministic, group-safe identity key for a project. It must
// match scripts/arvedeploy-runtime: strip the proj_/proj- prefix, keep only
// [a-z0-9-], and cap at 16 characters so the derived group name fits Linux's
// 32-character limit.
// AppKey exposes the key for other packages (database names, state paths).
func AppKey(projectID string) string { return appKey(projectID) }

func appKey(projectID string) string {
	key := strings.ToLower(projectID)
	key = strings.TrimPrefix(key, "proj_")
	key = strings.TrimPrefix(key, "proj-")
	var b strings.Builder
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	k := strings.Trim(b.String(), "-")
	if k == "" {
		k = "default"
	}
	if len(k) > 16 {
		k = strings.TrimRight(k[:16], "-")
	}
	return k
}

// appGroup is the per-project group that owns an application's release tree.
// Every app gets a distinct group, so one app cannot read another app's code.
func appGroup(projectID string) string {
	return "arvedeploy-app-" + appKey(projectID)
}

// RenderSystemdUnit generates a hardened systemd service unit for native Go or Next.js runtimes.
func RenderSystemdUnit(projectSlug, releaseDir, entrypoint string, port int, preset models.RuntimePreset, envFile string) string {
	memMax := "256M"
	tasksMax := "64"
	cpuQuota := "80%"
	execStart := filepath.Join(releaseDir, strings.TrimPrefix(entrypoint, "./"))
	if preset == models.PresetNextJSNode {
		memMax = "512M"
		tasksMax = "128"
		execStart = fmt.Sprintf("/usr/bin/node %s", filepath.Join(releaseDir, strings.TrimPrefix(entrypoint, "./")))
	}
	key := appKey(projectSlug)
	group := appGroup(projectSlug)

	return fmt.Sprintf(`[Unit]
Description=ARVEDEPLOY App (%s)
After=network.target

[Service]
Type=simple
# Per-application transient identity in a per-project group. Release code is
# read-only; writable state and cache are per-project systemd-managed private
# directories, never the release tree.
DynamicUser=true
SupplementaryGroups=%s
WorkingDirectory=%s
EnvironmentFile=%s
Environment=PORT=%d
Environment=HOME=/var/lib/arvedeploy/apps/%s
Environment=XDG_CACHE_HOME=/var/cache/arvedeploy/apps/%s
ExecStart=%s
Restart=on-failure
RestartSec=3
# SIGTERM, then SIGKILL after 20s, so a release that does not exit on its own
# is gone before the runtime helper's 30s stop timeout.
TimeoutStopSec=20s

# Hardening & cgroup resource limits
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadOnlyPaths=%s
ReadWritePaths=/var/lib/arvedeploy/apps/%s /var/cache/arvedeploy/apps/%s
MemoryMax=%s
CPUQuota=%s
TasksMax=%s

[Install]
WantedBy=multi-user.target
`, projectSlug, group, releaseDir, envFile, port, key, key, execStart, releaseDir, key, key, memMax, cpuQuota, tasksMax)
}
