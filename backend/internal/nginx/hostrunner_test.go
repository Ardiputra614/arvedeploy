package nginx

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestHostRunnerChecksNginxOutsideTheServiceView(t *testing.T) {
	found := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	missing := func(string) (string, error) { return "", errors.New("not found") }
	for name, tc := range map[string]struct {
		systemdDir string
		lookPath   func(string) (string, error)
		wantUnit   bool
	}{
		"systemd":        {t.TempDir(), found, true},
		"no systemd":     {t.TempDir() + "/missing", found, false},
		"no systemd-run": {t.TempDir(), missing, false},
	} {
		direct := &recordingRunner{}
		r := HostRunner{systemdDir: tc.systemdDir, lookPath: tc.lookPath,
			run: func(ctx context.Context, _, name string, args ...string) error { return direct.Run(ctx, name, args...) }}
		for _, args := range [][]string{{"nginx", "-t"}, {"systemctl", "reload", "nginx"}} {
			if err := r.Run(context.Background(), args[0], args[1:]...); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		check := direct.calls[0]
		if tc.wantUnit {
			if !strings.HasPrefix(check, "/usr/bin/systemd-run ") || !strings.Contains(check, " --wait ") ||
				!strings.HasSuffix(check, " -- /usr/bin/nginx -t") {
				t.Errorf("%s: check ran as %q", name, check)
			}
		} else if check != "nginx -t" {
			t.Errorf("%s: check ran as %q", name, check)
		}
		if direct.calls[1] != "systemctl reload nginx" {
			t.Errorf("%s: reload ran as %q", name, direct.calls[1])
		}
	}
}

// A rejected configuration must still reach the helper, which rolls back, and
// the message names nginx, not the systemd-run command around it.
func TestHostRunnerReportsAFailedCheck(t *testing.T) {
	r := HostRunner{
		systemdDir: t.TempDir(),
		lookPath:   func(string) (string, error) { return "/bin/false", nil },
	}
	err := r.Run(context.Background(), "nginx", "-t")
	if err == nil || !strings.HasPrefix(err.Error(), "nginx -t failed") {
		t.Fatalf("got %v", err)
	}
}
