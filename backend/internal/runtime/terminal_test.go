package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRuntimeHelperOpensSandboxedShell(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root the helper also checks the app group exists")
	}
	f := newFakeSystemd(t)
	rel := filepath.Join(f.releasesDir, "proj", "releases", "rel1")
	env := f.envFile(t, "terminal-abc.env", "FOO=bar\n", 0o600)

	if out, err := f.run(t, "shell", "arvedeploy-term-proj-abc", rel, env); err != nil {
		t.Fatalf("shell failed: %v: %s", err, out)
	}
	raw, err := os.ReadFile(f.runCapture)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"--unit=arvedeploy-term-proj-abc",
		"--pty",
		"--property=DynamicUser=yes",
		"--property=SupplementaryGroups=arvedeploy-app-proj",
		"--property=WorkingDirectory=" + rel,
		"--property=EnvironmentFile=" + env,
		"--property=NoNewPrivileges=yes",
		"--property=ProtectSystem=strict",
		"--property=CapabilityBoundingSet=",
		"--property=ReadOnlyPaths=" + rel,
		"--property=ReadWritePaths=/var/lib/arvedeploy/apps/proj /var/cache/arvedeploy/apps/proj",
		"--property=MemoryMax=512M",
		"--property=RuntimeMaxSec=1h",
		"--setenv=HOME=/var/lib/arvedeploy/apps/proj",
		"-l",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("systemd-run args missing %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"--property=User=", "--property=ReadWritePaths=" + rel, "Restart="} {
		if strings.Contains(got, bad) {
			t.Errorf("systemd-run args must not contain %q:\n%s", bad, got)
		}
	}
}

func TestRuntimeHelperRejectsUnsafeShell(t *testing.T) {
	f := newFakeSystemd(t)
	rel := filepath.Join(f.releasesDir, "proj", "releases", "rel1")
	env := f.envFile(t, "terminal-abc.env", "FOO=bar\n", 0o600)
	reserved := f.envFile(t, "reserved.env", "ARVEDEPLOY_MASTER_KEY=deadbeef\n", 0o600)
	if err := os.MkdirAll(filepath.Join(rel, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args []string
	}{
		{"app unit name", []string{"shell", "arvedeploy-app-proj-abc", rel, env}},
		{"bad unit", []string{"shell", "evil", rel, env}},
		{"outside releases", []string{"shell", "arvedeploy-term-x", t.TempDir(), env}},
		{"project dir", []string{"shell", "arvedeploy-term-x", filepath.Join(f.releasesDir, "proj"), env}},
		{"inside a release", []string{"shell", "arvedeploy-term-x", filepath.Join(rel, "sub"), env}},
		{"reserved env", []string{"shell", "arvedeploy-term-x", rel, reserved}},
		{"missing args", []string{"shell", "arvedeploy-term-x", rel}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := f.run(t, tc.args...); err == nil {
				t.Fatalf("expected rejection, got success: %s", out)
			}
		})
	}
}

func TestRuntimeHelperStopsTerminalUnit(t *testing.T) {
	f := newFakeSystemd(t)
	cmd := []string{"stop", "arvedeploy-term-proj-abc"}
	if out, err := f.run(t, cmd...); err != nil {
		t.Fatalf("stop failed: %v: %s", err, out)
	}
}

func TestTerminalCommandNeedsSystemd(t *testing.T) {
	m := &Manager{ReleasesDir: t.TempDir(), Mode: "process"}
	if _, _, err := m.TerminalCommand(TerminalSpec{ProjectID: "p1"}); !errors.Is(err, ErrTerminalUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestTerminalCommandWritesPrivateEnvAndCleansUp(t *testing.T) {
	root := t.TempDir()
	rel := filepath.Join(root, "proj_ab12", "releases", "rel1")
	if err := os.MkdirAll(rel, 0o750); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(root, "helper")
	capture := filepath.Join(root, "helper.args")
	writeExecutable(t, helper, "#!/bin/sh\nprintf '%s\\n' \"$@\" >> "+capture+"\n")
	m := &Manager{ReleasesDir: root, Mode: "systemd", RuntimeBin: helper}

	cmd, cleanup, err := m.TerminalCommand(TerminalSpec{
		ProjectID: "proj_ab12", ReleaseDir: rel, Port: 31000, Env: []string{"FOO=bar"}, Suffix: "a1B2",
	})
	if err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(root, "proj_ab12", "runtime", "terminal-a1b2.env")
	want := []string{helper, "shell", "arvedeploy-term-ab12-a1b2", rel, envFile}
	if strings.Join(cmd.Args, " ") != strings.Join(want, " ") {
		t.Fatalf("args = %v, want %v", cmd.Args, want)
	}
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "ARVEDEPLOY_") {
			t.Fatalf("control-plane variable leaked: %s", kv)
		}
	}
	info, err := os.Stat(envFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("env file mode = %v", info.Mode().Perm())
	}
	data, _ := os.ReadFile(envFile)
	if !strings.Contains(string(data), "FOO=bar") || !strings.Contains(string(data), "PORT=31000") {
		t.Fatalf("env file = %q", data)
	}

	cleanup()
	if _, err := os.Stat(envFile); !os.IsNotExist(err) {
		t.Fatalf("env file not removed: %v", err)
	}
	got, _ := os.ReadFile(capture)
	if !strings.Contains(string(got), "stop\narvedeploy-term-ab12-a1b2") {
		t.Fatalf("cleanup did not stop the unit: %q", got)
	}

	if _, _, err := m.TerminalCommand(TerminalSpec{ProjectID: "proj_ab12", ReleaseDir: t.TempDir(), Suffix: "x"}); err == nil {
		t.Fatal("release outside the releases tree was accepted")
	}
	if _, _, err := m.TerminalCommand(TerminalSpec{ProjectID: "proj_ab12", ReleaseDir: rel, Env: []string{"ARVEDEPLOY_MASTER_KEY=x"}, Suffix: "x"}); err == nil {
		t.Fatal("reserved variable was accepted")
	}
}
