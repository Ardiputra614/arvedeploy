package runtime

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ErrTerminalUnsupported means the server does not run apps as systemd units,
// so there is no sandboxed app identity to open a shell as.
var ErrTerminalUnsupported = errors.New("the terminal needs the systemd runtime mode")

// TerminalSpec describes the shell the dashboard terminal opens for a project.
type TerminalSpec struct {
	ProjectID  string
	ReleaseDir string
	Port       int
	Env        []string
	// Suffix makes the unit and env file unique per session ([a-z0-9]).
	Suffix string
}

// TerminalUnitName is the transient unit for one terminal session. The
// arvedeploy-term- prefix keeps it apart from app units (arvedeploy-app-).
func TerminalUnitName(projectID, suffix string) string {
	name := "arvedeploy-term-" + appKey(projectID) + "-" + sanitizeUnitPart(suffix)
	if len(name) > 120 {
		name = strings.TrimRight(name[:120], "-")
	}
	return name
}

func sanitizeUnitPart(v string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(v) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "x"
	}
	return b.String()
}

// TerminalCommand prepares a shell that runs as the project's app identity
// (DynamicUser in the project's group, same sandbox as the app) through the
// runtime helper. The caller attaches the returned command to a PTY. cleanup
// stops the unit and removes the session's environment file; call it once the
// command has exited.
func (m *Manager) TerminalCommand(spec TerminalSpec) (*exec.Cmd, func(), error) {
	if !m.systemdMode() {
		return nil, nil, ErrTerminalUnsupported
	}
	if !safePathSegment(spec.ProjectID) {
		return nil, nil, fmt.Errorf("invalid project id")
	}
	if err := validateEnv(spec.Env); err != nil {
		return nil, nil, err
	}
	if !pathWithin(m.ReleasesDir, spec.ReleaseDir) {
		return nil, nil, fmt.Errorf("release directory is outside the releases tree")
	}
	unit := TerminalUnitName(spec.ProjectID, spec.Suffix)
	runtimeDir := filepath.Join(m.ReleasesDir, spec.ProjectID, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o750); err != nil {
		return nil, nil, err
	}
	envFile := filepath.Join(runtimeDir, "terminal-"+sanitizeUnitPart(spec.Suffix)+".env")
	content := strings.Join(systemdEnv(spec.Env, spec.ReleaseDir, spec.Port), "\n") + "\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		return nil, nil, fmt.Errorf("write terminal environment: %w", err)
	}
	if err := os.Chmod(envFile, 0o600); err != nil {
		_ = os.Remove(envFile)
		return nil, nil, err
	}

	bin := m.RuntimeBin
	if bin == "" {
		bin = "/usr/local/sbin/arvedeploy-runtime"
	}
	var cmd *exec.Cmd
	if m.RunSudo {
		cmd = exec.Command("sudo", "-n", bin, "shell", unit, spec.ReleaseDir, envFile) //nolint:gosec // fixed helper path, validated args
	} else {
		cmd = exec.Command(bin, "shell", unit, spec.ReleaseDir, envFile) //nolint:gosec // fixed helper path, validated args
	}
	// Never pass the control plane's environment (master key, DSN) along.
	cmd.Env = []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"LANG=C.UTF-8",
		"TERM=xterm-256color",
	}
	cleanup := func() {
		_, _ = m.runtimeHelper("stop", unit)
		_ = os.Remove(envFile)
	}
	return cmd, cleanup, nil
}
