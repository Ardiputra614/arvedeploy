package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRuntimeHelperPurgesProjectData(t *testing.T) {
	f := newFakeSystemd(t)
	root := t.TempDir()
	state := filepath.Join(root, "apps")
	cache := filepath.Join(root, "cache")
	for _, dir := range []string{
		filepath.Join(state, "ab12", "uploads"),
		filepath.Join(cache, "ab12"),
		filepath.Join(state, "keep1"),
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command("sh", append([]string{helperPath(t)}, args...)...)
		cmd.Env = append(os.Environ(),
			"ARVEDEPLOY_SYSTEMD_RUN="+f.runBin,
			"ARVEDEPLOY_SYSTEMCTL="+f.ctlBin,
			"ARVEDEPLOY_RELEASES_ROOT="+f.releasesDir,
			"ARVEDEPLOY_STATE_ROOT="+state,
			"ARVEDEPLOY_CACHE_ROOT="+cache,
		)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	for _, bad := range []string{"", "..", "../x", "a/b", "-rf", "proj ab", "*"} {
		if out, err := run("purge", bad); err == nil {
			t.Fatalf("purge %q accepted: %s", bad, out)
		}
	}
	if out, err := run("purge", "proj_ab12", "extra"); err == nil {
		t.Fatalf("extra argument accepted: %s", out)
	}
	if out, err := run("purge", "proj_AB12"); err != nil {
		t.Fatalf("purge: %v %s", err, out)
	}
	for _, gone := range []string{filepath.Join(state, "ab12"), filepath.Join(cache, "ab12")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s still exists", gone)
		}
	}
	if _, err := os.Stat(filepath.Join(state, "keep1")); err != nil {
		t.Fatalf("other project's data removed: %v", err)
	}
	// Purging data that is already gone is fine.
	if out, err := run("purge", "proj_ab12"); err != nil {
		t.Fatalf("second purge: %v %s", err, out)
	}
}

func TestRemoveProjectFiles(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{ReleasesDir: dir}
	ro := filepath.Join(dir, "proj_1", "releases", "rel1", "dist")
	if err := os.MkdirAll(ro, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ro, "index.html"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	// Static releases are made read-only after the build.
	_ = os.Chmod(ro, 0o550)
	_ = os.Chmod(filepath.Dir(ro), 0o550)
	if err := os.MkdirAll(filepath.Join(dir, "proj_2"), 0o750); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"", ".", "..", "../x", "a/b"} {
		if err := m.RemoveProjectFiles(bad); err == nil {
			t.Fatalf("RemoveProjectFiles(%q) accepted", bad)
		}
	}
	if err := m.RemoveProjectFiles("proj_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "proj_1")); !os.IsNotExist(err) {
		t.Fatalf("project files left: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "proj_2")); err != nil {
		t.Fatalf("other project removed: %v", err)
	}
	// A project that never deployed has no files; that is not an error.
	if err := m.RemoveProjectFiles("proj_never"); err != nil {
		t.Fatal(err)
	}
	if err := m.StopProjectProcesses("proj_never"); err != nil {
		t.Fatal(err)
	}
	if err := (&Manager{}).RemoveProjectFiles("proj_1"); err == nil {
		t.Fatal("empty releases dir accepted")
	}
}

func TestPurgeProjectDataOutsideSystemd(t *testing.T) {
	m := &Manager{ReleasesDir: t.TempDir()}
	if err := m.PurgeProjectData(context.Background(), "proj_1"); err != nil {
		t.Fatal(err)
	}
	if err := m.PurgeProjectData(context.Background(), "../x"); err == nil {
		t.Fatal("bad id accepted")
	}
}
