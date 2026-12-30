package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// "arvedeploy update" downloads the repository to /tmp; the download must be
// gone afterwards, whether the installer worked or not.
func TestCLIUpdateRemovesItsDownload(t *testing.T) {
	cli := filepath.Join(filepath.Dir(helperScriptPath(t)), "arvedeploy")
	for _, tc := range []struct {
		name, installer string
		wantErr         bool
	}{
		{"installer succeeds", "exit 0", false},
		{"installer fails", "exit 3", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Six characters after the dot, like mktemp in the script.
			stale := mkdirTmp(t, "/tmp/arvedeploy-update.0ldAAA")
			recent := mkdirTmp(t, "/tmp/arvedeploy-update.n3wAAA")
			old := time.Now().Add(-48 * time.Hour)
			if err := os.Chtimes(stale, old, old); err != nil {
				t.Fatal(err)
			}

			root := t.TempDir()
			record := filepath.Join(root, "download")
			// Stands in for "git clone ... DIR": the last argument is the target.
			writeFake(t, filepath.Join(root, "git"), `#!/bin/sh
for dir in "$@"; do :; done
mkdir -p "$dir/scripts"
printf '%s' "$dir" > "$RECORD"
echo "$INSTALLER" > "$dir/scripts/install.sh"
`)
			cmd := exec.Command("bash", cli, "update")
			cmd.Env = append(os.Environ(),
				"PATH="+root+":"+os.Getenv("PATH"),
				"RECORD="+record,
				"INSTALLER="+tc.installer,
				"ARVEDEPLOY_ENV_FILE="+filepath.Join(root, "arvedeploy.env"),
			)
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, want error %v\n%s", err, tc.wantErr, out)
			}
			b, err := os.ReadFile(record)
			if err != nil {
				t.Fatalf("download did not start: %v\n%s", err, out)
			}
			download := string(b)
			if !strings.HasPrefix(download, "/tmp/arvedeploy-update.") {
				t.Fatalf("unexpected download folder %q", download)
			}
			if _, err := os.Stat(download); !os.IsNotExist(err) {
				os.RemoveAll(download)
				t.Errorf("%s left behind\n%s", download, out)
			}
			if _, err := os.Stat(stale); !os.IsNotExist(err) {
				t.Errorf("old leftover %s not removed", stale)
			}
			if _, err := os.Stat(recent); err != nil {
				t.Errorf("recent folder of another run was removed: %v", err)
			}
		})
	}
}

func mkdirTmp(t *testing.T, dir string) string {
	t.Helper()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}
