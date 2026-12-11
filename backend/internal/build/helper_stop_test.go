package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Stopping a deployment sends SIGTERM to the helper; it must stop the
// systemd build unit instead of leaving the build running in the background.
func TestBuildHelperStopsSandboxUnitOnTerm(t *testing.T) {
	f := newFakeBuildTools(t)
	if err := os.WriteFile(filepath.Join(f.workspace, "package.json"), []byte("{}"), 0o640); err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(f.root, "sandbox-started")
	stopped := filepath.Join(f.root, "systemctl-args")
	runBin := filepath.Join(f.bin, "systemd-run")
	writeFake(t, runBin, `#!/bin/sh
echo $$ > "`+started+`"
exec sleep 60
`)
	ctlBin := filepath.Join(f.bin, "systemctl")
	writeFake(t, ctlBin, `#!/bin/sh
printf '%s\n' "$*" >> "`+stopped+`"
kill "$(cat "`+started+`")" 2>/dev/null
`)

	cmd := exec.Command("sh", helperScriptPath(t), "run", f.workspace, "react-static", "dist", ".")
	cmd.Env = append(os.Environ(),
		"ARVEDEPLOY_BUILD_DIRECT=0",
		"ARVEDEPLOY_SYSTEMD_RUN="+runBin,
		"ARVEDEPLOY_SYSTEMCTL="+ctlBin,
		"ARVEDEPLOY_BUILDS_ROOT="+f.builds,
		"ARVEDEPLOY_NPM_BIN="+f.npm,
		"PATH="+f.bin+":"+os.Getenv("PATH"),
	)
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("sandbox never started:\n%s", out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a stopped build must not report success")
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("helper did not stop after SIGTERM:\n%s", out.String())
	}
	raw, err := os.ReadFile(stopped)
	if err != nil {
		t.Fatalf("systemctl stop was not called:\n%s", out.String())
	}
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "stop arvedeploy-build-") {
		t.Fatalf("unexpected systemctl call %q", raw)
	}
	if !strings.Contains(out.String(), "build stopped") {
		t.Fatalf("expected a stop message, got:\n%s", out.String())
	}
}
