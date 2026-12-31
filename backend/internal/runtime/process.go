package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ProcessState is persisted next to a release so the worker and API can find
// (or restart) a native application process after a restart.
type ProcessState struct {
	ProjectID string `json:"project_id"`
	ReleaseID string `json:"release_id"`
	PID       int    `json:"pid"`
	Port      int    `json:"port"`
	Command   string `json:"command"`
	// StartTicks is the kernel start time (field 22 of /proc/<pid>/stat). It is
	// persisted so a recycled PID is never mistaken for the original app process
	// and killed by a later stop/restart.
	StartTicks uint64     `json:"start_ticks,omitempty"`
	Unit       string     `json:"unit,omitempty"` // systemd transient unit name
	StartedAt  time.Time  `json:"started_at"`
	StoppedAt  *time.Time `json:"stopped_at,omitempty"`
}

var envKeyRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// portReservation covers the time an app needs until it listens on its port.
const portReservation = 3 * time.Minute

// AllocatePort returns the first free loopback port in the inclusive range. A
// port that was just handed out, or that belongs to an app that runs but does
// not listen (yet), is not free.
func (m *Manager) AllocatePort(min, max int) (int, error) {
	if min < 1 || max > 65535 || min > max {
		return 0, errors.New("invalid port range")
	}
	m.portMu.Lock()
	defer m.portMu.Unlock()
	now := time.Now()
	taken := bootPorts()
	for p := min; p <= max; p++ {
		if taken[p] || now.Before(m.reserved[p]) || !portAvailable(p) {
			continue
		}
		if m.reserved == nil {
			m.reserved = map[int]time.Time{}
		}
		m.reserved[p] = now.Add(portReservation)
		return p, nil
	}
	return 0, errors.New("no free port in range")
}

// bootPorts reads the ports of the apps the runtime helper keeps running.
func bootPorts() map[int]bool {
	ports := map[int]bool{}
	records, _ := filepath.Glob(filepath.Join(bootDir, "arvedeploy-app-*"))
	for _, record := range records {
		raw, err := os.ReadFile(record)
		if err != nil {
			continue
		}
		if fields := strings.Split(string(raw), "\n"); len(fields) > 3 {
			if port, err := strconv.Atoi(fields[3]); err == nil {
				ports[port] = true
			}
		}
	}
	return ports
}

func portAvailable(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// StartProcess launches an entrypoint inside releaseDir as a detached process
// group and records its PID/port. In DryRun mode it records the intended state
// without executing anything (used by unit tests and non-host environments).
func (m *Manager) StartProcess(ctx context.Context, projectID, releaseID, releaseDir, entrypoint string, env []string, port int) (*ProcessState, error) {
	if !safePathSegment(projectID) || !safePathSegment(releaseID) {
		return nil, errors.New("invalid project/release id")
	}
	if port <= 0 || port > 65535 {
		return nil, errors.New("invalid port")
	}
	if !pathWithin(m.ReleasesDir, releaseDir) || filepath.Clean(releaseDir) == filepath.Clean(m.ReleasesDir) {
		return nil, errors.New("release directory escapes releases root")
	}
	relEntry := strings.TrimPrefix(strings.TrimSpace(entrypoint), "./")
	if relEntry == "" || filepath.IsAbs(relEntry) || strings.Contains(relEntry, "..") {
		return nil, errors.New("invalid entrypoint")
	}
	bin := filepath.Join(releaseDir, relEntry)
	if !pathWithin(releaseDir, bin) {
		return nil, errors.New("entrypoint escapes release dir")
	}
	info, err := os.Stat(bin)
	if err != nil || info.IsDir() {
		return nil, fmt.Errorf("entrypoint not found: %s", entrypoint)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("entrypoint is not a regular file")
	}
	if info.Mode()&0o111 == 0 {
		return nil, errors.New("entrypoint is not executable")
	}
	if err := validateEnv(env); err != nil {
		return nil, err
	}
	if !portAvailable(port) {
		return nil, fmt.Errorf("port %d is already in use", port)
	}

	state := &ProcessState{
		ProjectID: projectID,
		ReleaseID: releaseID,
		Port:      port,
		Command:   bin,
		StartedAt: time.Now().UTC(),
	}
	if m.DryRun {
		if err := m.saveProcessState(state); err != nil {
			return nil, err
		}
		return state, nil
	}

	if m.systemdMode() {
		return m.startSystemd(projectID, releaseID, releaseDir, relEntry, env, port)
	}

	logDir := filepath.Join(m.ReleasesDir, projectID, "logs")
	if err := os.MkdirAll(logDir, 0o750); err != nil {
		return nil, err
	}
	logFile, err := openRotatedLog(m.LogPath(projectID, releaseID))
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	// The process is deliberately not tied to ctx: a deployment request may
	// finish while the application keeps serving. Lifecycle is managed by
	// StopProcess/EnsureProcess using the persisted PID.
	cmd := exec.CommandContext(context.Background(), bin) //nolint:gosec // entrypoint validated within release dir
	cmd.Dir = releaseDir
	// Never inherit the control-plane environment: it contains the master key,
	// database DSN, webhook secret and other ARVEDEPLOY credentials that a
	// deployed application must not be able to read.
	cmd.Env = processEnv(env, releaseDir, port)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start process: %w", err)
	}
	state.PID = cmd.Process.Pid
	if ticks, err := procStartTicks(state.PID); err == nil {
		state.StartTicks = ticks
	}
	if err := m.saveProcessState(state); err != nil {
		_ = syscall.Kill(-state.PID, syscall.SIGKILL)
		return nil, err
	}
	// Reap the child in the background so it cannot become a zombie (which
	// would make kill(pid, 0) report a stopped process as alive forever).
	go func() { _ = cmd.Wait() }()
	return state, nil
}

func validateEnv(env []string) error {
	for _, kv := range env {
		key, value, ok := strings.Cut(kv, "=")
		if !ok || !envKeyRegex.MatchString(key) {
			return fmt.Errorf("invalid environment variable name %q", key)
		}
		if strings.HasPrefix(key, "ARVEDEPLOY_") {
			return fmt.Errorf("environment variable %q is reserved", key)
		}
		if strings.ContainsRune(kv, 0) {
			return errors.New("environment variable contains NUL")
		}
		if strings.ContainsAny(value, "\n\r") {
			return fmt.Errorf("environment variable %q contains a newline", key)
		}
		// The systemd runtime writes values into an EnvironmentFile, whose
		// parser honours quotes and backslash line continuations. Reject those
		// so a tenant value cannot swallow or merge the following lines.
		if strings.ContainsAny(value, "'\"\\") {
			return fmt.Errorf("environment variable %q contains characters that are unsafe in an environment file", key)
		}
	}
	return nil
}

// processEnv builds the environment for a deployed application. It deliberately
// starts from a small allowlist instead of os.Environ() so the control plane's
// master key, database DSN and webhook secret are never inherited by user code.
func processEnv(env []string, releaseDir string, port int) []string {
	out := []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"TZ=UTC",
		"HOME=" + releaseDir,
		"TMPDIR=/tmp",
		fmt.Sprintf("PORT=%d", port),
	}
	// "${PORT}" in a value becomes this release's port, so apps that read a
	// different variable (e.g. APP_ADDR=127.0.0.1:${PORT}) work unchanged.
	portStr := strconv.Itoa(port)
	for _, kv := range env {
		out = append(out, strings.ReplaceAll(kv, "${PORT}", portStr))
	}
	return out
}

// systemdEnv is the EnvironmentFile content for a transient unit. The runtime
// helper sets HOME to the per-unit systemd StateDirectory, so process-mode HOME
// must not be written here (EnvironmentFile would override the helper).
func systemdEnv(env []string, releaseDir string, port int) []string {
	lines := processEnv(env, releaseDir, port)
	filtered := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(line, "HOME=") {
			continue
		}
		filtered = append(filtered, line)
	}
	return filtered
}

func (m *Manager) systemdMode() bool {
	return strings.EqualFold(strings.TrimSpace(m.Mode), "systemd")
}

// unitName derives a stable, valid systemd unit name from the release IDs.
func unitName(projectID, releaseID string) string {
	raw := strings.ToLower("arvedeploy-app-" + projectID + "-" + releaseID)
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if len(name) > 120 {
		name = strings.TrimRight(name[:120], "-")
	}
	return name
}

func (m *Manager) runtimeHelper(args ...string) (string, error) {
	bin := m.RuntimeBin
	if bin == "" {
		bin = "/usr/local/sbin/arvedeploy-runtime"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if m.RunSudo {
		cmd = exec.CommandContext(ctx, "sudo", append([]string{"-n", bin}, args...)...) //nolint:gosec // fixed helper path
	} else {
		cmd = exec.CommandContext(ctx, bin, args...) //nolint:gosec // fixed helper path
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("runtime helper %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// startSystemd launches the release through the constrained runtime helper as a
// transient systemd unit owned by arvedeploy-apps, with sandboxing and cgroup
// limits. The control-plane environment is never written to the unit.
func (m *Manager) startSystemd(projectID, releaseID, releaseDir, entrypoint string, env []string, port int) (*ProcessState, error) {
	runtimeDir := filepath.Join(m.ReleasesDir, projectID, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o750); err != nil {
		return nil, err
	}
	envFile := filepath.Join(runtimeDir, releaseID+".env")
	content := strings.Join(systemdEnv(env, releaseDir, port), "\n") + "\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		return nil, fmt.Errorf("write runtime environment: %w", err)
	}
	if err := os.Chmod(envFile, 0o600); err != nil {
		return nil, err
	}

	logFile := m.LogPath(projectID, releaseID)
	if err := os.MkdirAll(filepath.Dir(logFile), 0o750); err != nil {
		return nil, err
	}
	// Create the log as the worker so it can read it back (TailLog); systemd
	// appends to the existing file.
	if f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640); err == nil {
		_ = f.Close()
	}

	unit := unitName(projectID, releaseID)
	if _, err := m.runtimeHelper("start", unit, releaseDir, entrypoint, strconv.Itoa(port), envFile, logFile); err != nil {
		return nil, err
	}

	state := &ProcessState{
		ProjectID: projectID,
		ReleaseID: releaseID,
		Unit:      unit,
		Port:      port,
		Command:   filepath.Join(releaseDir, entrypoint),
		StartedAt: time.Now().UTC(),
	}
	if err := m.saveProcessState(state); err != nil {
		_, _ = m.runtimeHelper("stop", unit)
		return nil, err
	}
	return state, nil
}

// bootDir is where the runtime helper keeps how each running app was started.
// Replaced in tests.
var bootDir = "/var/lib/arvedeploy-boot"

// RememberForBoot makes sure a running release is started again after a
// reboot. The helper notes that down at every start; this covers apps that
// were started by an older version.
func (m *Manager) RememberForBoot(projectID, releaseID, releaseDir string) error {
	if !m.systemdMode() || m.DryRun {
		return nil
	}
	state, err := m.LoadProcessState(projectID, releaseID)
	if err != nil {
		return err
	}
	if state.Unit == "" || state.Port <= 0 {
		return nil
	}
	if _, err := os.Stat(filepath.Join(bootDir, state.Unit)); err == nil {
		return nil
	}
	entrypoint, err := filepath.Rel(releaseDir, state.Command)
	if err != nil {
		return err
	}
	envFile := filepath.Join(m.ReleasesDir, projectID, "runtime", releaseID+".env")
	_, err = m.runtimeHelper("remember", state.Unit, releaseDir, entrypoint, strconv.Itoa(state.Port), envFile, m.LogPath(projectID, releaseID))
	return err
}

func (m *Manager) systemdActive(unit string) bool {
	_, err := m.runtimeHelper("active", unit)
	return err == nil
}

const maxLogBytes = 10 << 20

// openRotatedLog keeps release logs bounded so a chatty application cannot fill
// the disk. The previous log is kept once as <name>.1.
func openRotatedLog(path string) (*os.File, error) {
	if info, err := os.Stat(path); err == nil && info.Size() >= maxLogBytes {
		_ = os.Remove(path + ".1")
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
}

// StopProcess terminates the process group with SIGTERM, escalates to SIGKILL
// after a grace period, and records the stop time. It is safe to call twice.
func (m *Manager) StopProcess(state *ProcessState) error {
	if state == nil {
		return nil
	}
	if !safePathSegment(state.ProjectID) || !safePathSegment(state.ReleaseID) {
		return errors.New("invalid process state")
	}
	now := time.Now().UTC()
	if state.Unit != "" {
		if _, err := m.runtimeHelper("stop", state.Unit); err != nil {
			return err
		}
	} else if state.PID > 0 && processMatchesState(state) {
		_ = syscall.Kill(-state.PID, syscall.SIGTERM)
		if !waitForExit(state.PID, 5*time.Second) {
			_ = syscall.Kill(-state.PID, syscall.SIGKILL)
			if !waitForExit(state.PID, 2*time.Second) {
				return fmt.Errorf("process %d did not exit after SIGKILL", state.PID)
			}
		}
	}
	state.StoppedAt = &now
	if err := m.saveProcessState(state); err != nil {
		return err
	}
	return nil
}

// StopReleaseProcess loads and stops a persisted release process. Missing state
// is treated as already stopped.
func (m *Manager) StopReleaseProcess(projectID, releaseID string) error {
	state, err := m.LoadProcessState(projectID, releaseID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return m.StopProcess(state)
}

// EnsureProcess returns a running process for a release, restarting it on its
// previously recorded port (or a new free port) when necessary.
func (m *Manager) EnsureProcess(ctx context.Context, projectID, releaseID, releaseDir, entrypoint string, env []string) (*ProcessState, error) {
	if state, err := m.LoadProcessState(projectID, releaseID); err == nil && state.Port > 0 && state.StoppedAt == nil && m.stateRunning(state) {
		return state, nil
	}
	port := 0
	if state, err := m.LoadProcessState(projectID, releaseID); err == nil && state.Port > 0 && portAvailable(state.Port) {
		port = state.Port
	}
	if port == 0 {
		allocated, err := m.AllocatePort(30000, 39999)
		if err != nil {
			return nil, err
		}
		port = allocated
	}
	return m.StartProcess(ctx, projectID, releaseID, releaseDir, entrypoint, env, port)
}

// IsProcessRunning reports whether a persisted release process is still alive.
func (m *Manager) IsProcessRunning(projectID, releaseID string) bool {
	state, err := m.LoadProcessState(projectID, releaseID)
	if err != nil || state.StoppedAt != nil {
		return false
	}
	return m.stateRunning(state)
}

// stateRunning checks systemd units and legacy process state uniformly.
func (m *Manager) stateRunning(state *ProcessState) bool {
	if state == nil {
		return false
	}
	if state.Unit != "" {
		return m.systemdActive(state.Unit)
	}
	return state.PID > 0 && processMatchesState(state)
}

// processMatchesState reports whether the PID recorded in state still belongs to
// the process ARVEDEPLOY started. PIDs are recycled, so kill(pid, 0) alone is not
// enough to safely stop an application after a long time or a host reboot.
func processMatchesState(state *ProcessState) bool {
	if state == nil || !processAlive(state.PID) {
		return false
	}
	if state.StartTicks == 0 {
		// We could not record a start time when the process was launched, so we
		// cannot prove this PID still belongs to us. Treat it as not matching to
		// avoid signalling a recycled PID; a stale process is safer than
		// killing an unrelated one.
		return false
	}
	ticks, err := procStartTicks(state.PID)
	return err == nil && ticks == state.StartTicks
}

// procStartTicks reads the process start time from /proc/<pid>/stat (field 22).
func procStartTicks(pid int) (uint64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	end := bytes.LastIndexByte(raw, ')')
	if end < 0 || end+2 >= len(raw) {
		return 0, errors.New("malformed process stat")
	}
	fields := strings.Fields(string(raw[end+2:]))
	// fields[0] is field 3 (state); starttime is field 22, so index 19.
	if len(fields) < 20 {
		return 0, errors.New("malformed process stat")
	}
	return strconv.ParseUint(fields[19], 10, 64)
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	// A released child that has exited can linger as a zombie until its parent
	// reaps it. Treat zombies as stopped so StopProcess does not wait forever.
	if isZombie(pid) {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func isZombie(pid int) bool {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	// Format: pid (comm) state ...; comm may contain spaces or parentheses.
	end := bytes.LastIndexByte(raw, ')')
	return end >= 0 && end+2 < len(raw) && raw[end+2] == 'Z'
}

func waitForExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return !processAlive(pid)
}

func (m *Manager) LoadProcessState(projectID, releaseID string) (*ProcessState, error) {
	if !safePathSegment(projectID) || !safePathSegment(releaseID) {
		return nil, errors.New("invalid project/release id")
	}
	b, err := os.ReadFile(m.processStatePath(projectID, releaseID))
	if err != nil {
		return nil, err
	}
	var s ProcessState
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (m *Manager) saveProcessState(s *ProcessState) error {
	if !safePathSegment(s.ProjectID) || !safePathSegment(s.ReleaseID) {
		return errors.New("invalid process state")
	}
	p := m.processStatePath(s.ProjectID, s.ReleaseID)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (m *Manager) processStatePath(projectID, releaseID string) string {
	return filepath.Join(m.ReleasesDir, projectID, "runtime", releaseID+".json")
}

// TailLog returns up to n last lines of a release's process log.
func (m *Manager) TailLog(projectID, releaseID string, n int) []string {
	f, err := os.Open(m.LogPath(projectID, releaseID))
	if err != nil {
		return nil
	}
	defer f.Close()
	const window = 8 * 1024
	if st, err := f.Stat(); err == nil && st.Size() > window {
		_, _ = f.Seek(st.Size()-window, io.SeekStart)
	}
	b, _ := io.ReadAll(io.LimitReader(f, window))
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := lines[:0]
	for _, l := range lines {
		if l = strings.TrimRight(l, "\r"); l != "" {
			if len(l) > 500 {
				l = l[:500] + "…"
			}
			out = append(out, l)
		}
	}
	return out
}

// LogPath is the stdout/stderr log path for a native release process.
func (m *Manager) LogPath(projectID, releaseID string) string {
	return filepath.Join(m.ReleasesDir, projectID, "logs", releaseID+".log")
}

func (m *Manager) ReadPID(projectID, releaseID string) (int, error) {
	s, err := m.LoadProcessState(projectID, releaseID)
	if err != nil {
		return 0, err
	}
	return s.PID, nil
}

func (m *Manager) PortFromState(projectID, releaseID string) (int, error) {
	s, err := m.LoadProcessState(projectID, releaseID)
	if err != nil {
		return 0, err
	}
	return s.Port, nil
}

func ParsePort(s string) int {
	p, _ := strconv.Atoi(strings.TrimSpace(s))
	return p
}

// PruneReleases removes old immutable release directories while keeping the
// active release, any explicitly protected release IDs (for example the
// previous active release used for rollback), and the newest `retain` releases.
// Process state and logs for removed releases are removed as well.
func (m *Manager) PruneReleases(projectID string, protected map[string]bool, retain int) ([]string, error) {
	if !safePathSegment(projectID) {
		return nil, errors.New("invalid project id")
	}
	if retain <= 0 {
		retain = 3
	}
	root := filepath.Join(m.ReleasesDir, projectID, "releases")
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	type candidate struct {
		name    string
		modTime time.Time
	}
	var dirs []candidate
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		dirs = append(dirs, candidate{name: e.Name(), modTime: info.ModTime()})
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].modTime.After(dirs[j].modTime) })

	var removed []string
	for i, d := range dirs {
		if i < retain || protected[d.name] {
			continue
		}
		if !safePathSegment(d.name) {
			continue
		}
		dir := filepath.Join(root, d.name)
		if !pathWithin(root, dir) {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return removed, fmt.Errorf("remove release %s: %w", d.name, err)
		}
		_ = os.Remove(m.processStatePath(projectID, d.name))
		_ = os.Remove(m.LogPath(projectID, d.name))
		_ = os.Remove(m.LogPath(projectID, d.name) + ".1")
		removed = append(removed, d.name)
	}
	return removed, nil
}

// DetectEntrypoint looks for an executable file in a release directory. It
// checks the release root first and then the conventional bin/ directory.
func DetectEntrypoint(releaseDir string) (string, error) {
	for _, sub := range []string{"", "bin"} {
		dir := filepath.Join(releaseDir, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		var names []string
		for _, e := range entries {
			if e.IsDir() || e.Name() == "manifest.json" {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			if info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		if len(names) > 0 {
			if sub == "" {
				return names[0], nil
			}
			return filepath.Join(sub, names[0]), nil
		}
	}
	return "", errors.New("no executable entrypoint found in release")
}

// ParseManifestEntrypoint extracts the entrypoint from a release manifest JSON
// blob. It returns an empty string when the manifest is absent or malformed.
func ParseManifestEntrypoint(manifestJSON string) string {
	var m struct {
		Entrypoint string `json:"entrypoint"`
	}
	if err := json.Unmarshal([]byte(manifestJSON), &m); err != nil {
		return ""
	}
	entry := strings.TrimPrefix(strings.TrimSpace(m.Entrypoint), "./")
	if entry == "" || filepath.IsAbs(entry) || strings.Contains(entry, "..") {
		return ""
	}
	return entry
}
