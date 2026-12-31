package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func helperPath(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test path")
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "scripts", "arvedeploy-runtime")
}

type fakeSystemd struct {
	runCapture  string
	ctlCapture  string
	runBin      string
	ctlBin      string
	releasesDir string
}

func newFakeSystemd(t *testing.T) *fakeSystemd {
	t.Helper()
	root := t.TempDir()
	releases := filepath.Join(root, "releases")
	f := &fakeSystemd{
		runCapture:  filepath.Join(root, "systemd-run.args"),
		ctlCapture:  filepath.Join(root, "systemctl.args"),
		runBin:      filepath.Join(root, "systemd-run"),
		ctlBin:      filepath.Join(root, "systemctl"),
		releasesDir: releases,
	}
	if err := os.MkdirAll(filepath.Join(releases, "proj", "releases", "rel1"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(releases, "proj", "runtime"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(releases, "proj", "logs"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(releases, "proj", "releases", "rel1", "app"), "#!/bin/sh\nexit 0\n")
	writeExecutable(t, f.runBin, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CAPTURE\"\nexit 0\n")
	writeExecutable(t, f.ctlBin, "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$CAPTURE\"\ncase \"$1\" in is-active) [ \"${FAKE_ACTIVE:-0}\" -ne 0 ] || echo active; exit \"${FAKE_ACTIVE:-0}\" ;; *) exit 0 ;; esac\n")
	return f
}

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeSystemd) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{helperPath(t)}, args...)...)
	cmd.Env = append(os.Environ(),
		"ARVEDEPLOY_SYSTEMD_RUN="+f.runBin,
		"ARVEDEPLOY_SYSTEMCTL="+f.ctlBin,
		"ARVEDEPLOY_RELEASES_ROOT="+f.releasesDir,
		"CAPTURE="+f.runCapture,
	)
	if os.Getenv("ARVEDEPLOY_BOOT_DIR") == "" {
		cmd.Env = append(cmd.Env, "ARVEDEPLOY_BOOT_DIR="+filepath.Join(filepath.Dir(f.releasesDir), "boot"))
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f *fakeSystemd) envFile(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(f.releasesDir, "proj", "runtime", name)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRuntimeHelperStartsHardenedUnit(t *testing.T) {
	f := newFakeSystemd(t)
	rel := filepath.Join(f.releasesDir, "proj", "releases", "rel1")
	env := f.envFile(t, "rel1.env", "PORT=30000\nFOO=bar\n", 0o600)
	log := filepath.Join(f.releasesDir, "proj", "logs", "rel1.log")

	if out, err := f.run(t, "start", "arvedeploy-app-proj-rel1", rel, "app", "30000", env, log); err != nil {
		t.Fatalf("start failed: %v: %s", err, out)
	}
	raw, err := os.ReadFile(f.runCapture)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"--property=DynamicUser=yes",
		"--property=SupplementaryGroups=arvedeploy-app-proj",
		"--property=ReadWritePaths=/var/lib/arvedeploy/apps/proj /var/cache/arvedeploy/apps/proj",
		"--property=NoNewPrivileges=yes",
		"--property=ProtectSystem=strict",
		"--property=ProtectHome=yes",
		"--property=PrivateTmp=yes",
		"--property=MemoryMax=512M",
		"--property=CPUQuota=80%",
		"--property=TasksMax=256",
		// An app that ignores SIGTERM must be killed before the helper's
		// 30s stop timeout, or the old release lingers after a deploy.
		"--property=TimeoutStopSec=20s",
		"--property=CapabilityBoundingSet=",
		"--property=RestrictNamespaces=yes",
		"--property=PrivateDevices=yes",
		"--property=PrivateIPC=yes",
		"--property=RemoveIPC=yes",
		"--property=UMask=0007",
		"--property=ReadOnlyPaths=" + rel,
		"--setenv=HOME=/var/lib/arvedeploy/apps/proj",
		"--setenv=XDG_CACHE_HOME=/var/cache/arvedeploy/apps/proj",
		rel + "/app",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("systemd-run args missing %q:\n%s", want, got)
		}
	}
	// The release tree must never be writable and the shared app user must not
	// be used as the unit identity anymore.
	for _, bad := range []string{
		"--property=User=arvedeploy-apps",
		"--property=ReadWritePaths=" + rel,
		"--property=StateDirectory=",
		"--property=CacheDirectory=",
	} {
		if strings.Contains(got, bad) {
			t.Errorf("systemd-run args must not contain %q:\n%s", bad, got)
		}
	}
}

func TestRuntimeHelperRejectsUnsafeStart(t *testing.T) {
	f := newFakeSystemd(t)
	rel := filepath.Join(f.releasesDir, "proj", "releases", "rel1")
	env := f.envFile(t, "rel1.env", "FOO=bar\n", 0o600)
	reserved := f.envFile(t, "reserved.env", "ARVEDEPLOY_MASTER_KEY=deadbeef\n", 0o600)
	worldReadable := f.envFile(t, "world.env", "FOO=bar\n", 0o644)
	outside := t.TempDir()

	cases := []struct {
		name string
		args []string
	}{
		{"bad unit", []string{"start", "evil", rel, "app", "30000", env, filepath.Join(f.releasesDir, "proj", "logs", "x.log")}},
		{"outside release", []string{"start", "arvedeploy-app-x", outside, "app", "30000", env, filepath.Join(f.releasesDir, "proj", "logs", "x.log")}},
		{"entry escape", []string{"start", "arvedeploy-app-x", rel, "../app", "30000", env, filepath.Join(f.releasesDir, "proj", "logs", "x.log")}},
		{"entry missing", []string{"start", "arvedeploy-app-x", rel, "missing", "30000", env, filepath.Join(f.releasesDir, "proj", "logs", "x.log")}},
		{"bad port", []string{"start", "arvedeploy-app-x", rel, "app", "80", env, filepath.Join(f.releasesDir, "proj", "logs", "x.log")}},
		{"reserved env", []string{"start", "arvedeploy-app-x", rel, "app", "30000", reserved, filepath.Join(f.releasesDir, "proj", "logs", "x.log")}},
		{"env permissions", []string{"start", "arvedeploy-app-x", rel, "app", "30000", worldReadable, filepath.Join(f.releasesDir, "proj", "logs", "x.log")}},
		{"log outside", []string{"start", "arvedeploy-app-x", rel, "app", "30000", env, "/tmp/escape.log"}},
		{"unknown command", []string{"exec", "arvedeploy-app-x"}},
		{"stop bad unit", []string{"stop", "evil"}},
		{"active bad unit", []string{"active", "evil"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := f.run(t, tc.args...); err == nil {
				t.Fatalf("expected rejection, got success: %s", out)
			}
		})
	}
}

func TestRuntimeHelperActiveUsesSystemctl(t *testing.T) {
	f := newFakeSystemd(t)
	if out, err := f.run(t, "active", "arvedeploy-app-proj-rel1"); err != nil {
		t.Fatalf("active should succeed when systemctl reports active: %v %s", err, out)
	}
	cmd := exec.Command("sh", helperPath(t), "active", "arvedeploy-app-proj-rel1")
	cmd.Env = append(os.Environ(),
		"ARVEDEPLOY_SYSTEMD_RUN="+f.runBin,
		"ARVEDEPLOY_SYSTEMCTL="+f.ctlBin,
		"ARVEDEPLOY_RELEASES_ROOT="+f.releasesDir,
		"CAPTURE="+f.ctlCapture,
		"FAKE_ACTIVE=1",
	)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("active should fail when systemctl reports inactive: %s", out)
	}
}

func TestUnitNameSanitized(t *testing.T) {
	name := unitName("Proj_One", "Rel:2")
	if !strings.HasPrefix(name, "arvedeploy-app-") {
		t.Fatalf("unexpected unit name %q", name)
	}
	if strings.ContainsAny(name, "_ :") {
		t.Fatalf("unit name was not sanitized: %q", name)
	}
	if len(name) > 120 {
		t.Fatalf("unit name too long: %d", len(name))
	}
}

// Every started app is noted down, "boot" starts it again with the same
// arguments, and a stopped one is forgotten.
func TestRuntimeHelperBootRecords(t *testing.T) {
	f := newFakeSystemd(t)
	boot := filepath.Join(t.TempDir(), "boot")
	t.Setenv("ARVEDEPLOY_BOOT_DIR", boot)
	release := filepath.Join(f.releasesDir, "proj", "releases", "rel1")
	env := f.envFile(t, "rel1.env", "A=1\n", 0o600)
	logFile := filepath.Join(f.releasesDir, "proj", "logs", "rel1.log")
	unit := "arvedeploy-app-proj-rel1"
	t.Setenv("FAKE_ACTIVE", "3")
	if out, err := f.run(t, "start", unit, release, "app", "31000", env, logFile); err != nil {
		t.Fatalf("start: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(boot, unit)); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(f.runCapture)
	if out, err := f.run(t, "boot"); err != nil {
		t.Fatalf("boot: %v %s", err, out)
	}
	raw, err := os.ReadFile(f.runCapture)
	if err != nil || !strings.Contains(string(raw), "--unit="+unit) || !strings.Contains(string(raw), "PORT=31000") {
		t.Fatalf("boot did not start the app: %v %s", err, raw)
	}
	if out, err := f.run(t, "stop", unit); err != nil {
		t.Fatalf("stop: %v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(boot, unit)); !os.IsNotExist(err) {
		t.Fatalf("record must be gone: %v", err)
	}
	if out, err := f.run(t, "remember", unit, "/etc", "passwd", "31000", env, logFile); err == nil {
		t.Fatalf("remember must check its arguments: %s", out)
	}
}

func TestAllocatePortSkipsReservedAndRecordedPorts(t *testing.T) {
	old := bootDir
	bootDir = t.TempDir()
	defer func() { bootDir = old }()
	m := &Manager{}
	first, err := m.AllocatePort(36100, 36199)
	if err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf("u\n/d\napp\n%d\n/e\n/l\n", first+1)
	if err := os.WriteFile(filepath.Join(bootDir, "arvedeploy-app-x"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := m.AllocatePort(36100, 36199)
	if err != nil || second <= first+1 {
		t.Fatalf("second port %d after %d: %v", second, first, err)
	}
}
