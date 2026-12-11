package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const maxRunnerOutput = 1024 * 1024

// stopGrace is how long the helper gets to stop its build sandbox after a
// deployment is stopped or the worker shuts down, before it is killed.
const stopGrace = 15 * time.Second

// SystemRunner invokes the constrained arvedeploy-build helper. The helper
// validates every argument, checks out the exact commit, and runs the fixed
// build command as the unprivileged arvedeploy-apps user in a systemd sandbox.
type SystemRunner struct {
	HelperBin string
	UseSudo   bool
}

func (r *SystemRunner) helper() (string, error) {
	bin := strings.TrimSpace(r.HelperBin)
	if bin == "" {
		bin = "/usr/local/sbin/arvedeploy-build"
	}
	if !filepath.IsAbs(bin) {
		return "", errors.New("build helper path must be absolute")
	}
	return bin, nil
}

func (r *SystemRunner) Resolve(ctx context.Context, repoURL, branch, tokenFile string) (string, error) {
	out, err := r.run(ctx, "resolve", repoURL, branch, tokenFile)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1]), nil
}

func (r *SystemRunner) Checkout(ctx context.Context, workspace, repoURL, sha, tokenFile string) (string, error) {
	return r.run(ctx, "checkout", workspace, repoURL, sha, tokenFile)
}

func (r *SystemRunner) Build(ctx context.Context, workspace string, spec Spec) (string, error) {
	args := []string{"run", workspace, string(spec.Preset), spec.OutputDir, spec.BuildTarget}
	for _, kv := range [][2]string{{"go", spec.GoVersion}, {"node", spec.NodeVersion}, {"php", spec.PHPVersion}} {
		if kv[1] != "" {
			args = append(args, kv[0]+"="+kv[1])
		}
	}
	return r.run(ctx, args...)
}

// Hints reads go.mod, .nvmrc/.node-version and package.json engines from
// the checkout through the helper (the checkout belongs to root).
func (r *SystemRunner) Hints(ctx context.Context, workspace string, spec Spec) (string, error) {
	return r.run(ctx, "hints", workspace, string(spec.Preset), spec.OutputDir, spec.BuildTarget)
}

func (r *SystemRunner) Cleanup(ctx context.Context, workspace string) error {
	_, err := r.run(ctx, "cleanup", workspace)
	return err
}

func (r *SystemRunner) run(ctx context.Context, args ...string) (string, error) {
	bin, err := r.helper()
	if err != nil {
		return "", err
	}
	var cmd *exec.Cmd
	if r.UseSudo {
		cmd = exec.CommandContext(ctx, "sudo", append([]string{"-n", bin}, args...)...) //nolint:gosec // fixed helper path
	} else {
		cmd = exec.CommandContext(ctx, bin, args...) //nolint:gosec // fixed helper path
	}
	// On cancellation send SIGTERM rather than SIGKILL: sudo passes it on to
	// the helper, which stops the systemd build unit. A killed sudo would
	// leave the build running in its sandbox until its timeout.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopGrace
	out := newHeadTail(maxRunnerOutput)
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		if last := lastLine(out.String()); last != "" {
			return out.String(), fmt.Errorf("arvedeploy-build %s: %w: %s", args[0], err, last)
		}
		return out.String(), fmt.Errorf("arvedeploy-build %s: %w", args[0], err)
	}
	return out.String(), nil
}

// lastLine returns the last non-empty output line (capped), which is usually
// the reason a helper step failed, so it can be shown in the deployment error.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			if len(l) > 300 {
				l = l[:300]
			}
			return l
		}
	}
	return ""
}

var _ io.Writer = (*headTail)(nil)
