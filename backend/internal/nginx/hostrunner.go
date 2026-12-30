package nginx

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// HostRunner is the root helper's runner. The helper is started by the API
// and worker through sudo, so it inherits their read-only view of the server
// (ProtectSystem=strict). "nginx -t" opens nginx's pid file for writing and
// fails there with "Read-only file system". Opening that one file up in the
// units is not enough: nginx makes a new pid file at every restart, and the
// exception only covers the old one.
//
// The check therefore runs as its own short systemd unit, outside that view.
// Only the fixed "nginx -t" goes there. Everything else, like "systemctl
// reload nginx", which systemd carries out itself, runs directly.
type HostRunner struct {
	// Replaced in tests.
	systemdDir string
	lookPath   func(string) (string, error)
	run        func(ctx context.Context, label, name string, args ...string) error
}

func (r HostRunner) Run(ctx context.Context, name string, args ...string) error {
	systemdDir, lookPath, run := r.systemdDir, r.lookPath, r.run
	if systemdDir == "" {
		systemdDir = "/run/systemd/system"
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if run == nil {
		run = runCommand
	}
	label := strings.Join(append([]string{name}, args...), " ")
	if label != "nginx -t" {
		return run(ctx, label, name, args...)
	}
	// Without systemd there is no read-only view to get out of.
	info, statErr := os.Stat(systemdDir)
	systemdRun, runErr := lookPath("systemd-run")
	nginxBin, nginxErr := lookPath("nginx")
	if statErr != nil || !info.IsDir() || runErr != nil || nginxErr != nil {
		return run(ctx, label, name, args...)
	}
	return run(ctx, label, systemdRun, "--quiet", "--wait", "--pipe", "--collect",
		"--service-type=oneshot", "--property=TimeoutStartSec=45",
		fmt.Sprintf("--unit=arvedeploy-nginx-check-%d", os.Getpid()),
		"--", nginxBin, "-t")
}
