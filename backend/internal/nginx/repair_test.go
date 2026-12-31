package nginx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// brokenTest answers "nginx -t" like nginx would: it fails for the first site
// that contains the word BROKEN or uses a certificate that does not exist.
type brokenTest struct {
	dir    string
	always string
}

func (b *brokenTest) Run(_ context.Context, _ string, args ...string) error {
	if len(args) == 0 || args[0] != "-t" {
		return nil
	}
	if b.always != "" {
		return errors.New(b.always)
	}
	sites, _ := filepath.Glob(filepath.Join(b.dir, "*.conf"))
	for _, site := range sites {
		raw, _ := os.ReadFile(site)
		if strings.Contains(string(raw), "BROKEN") {
			return fmt.Errorf(`nginx: [emerg] unknown directive "BROKEN" in %s:3`, site)
		}
		if strings.Contains(string(raw), "/gone/fullchain.pem") {
			return errors.New(`nginx: [emerg] cannot load certificate "/gone/fullchain.pem": BIO_new_file() failed`)
		}
	}
	return nil
}

func writeSite(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".conf"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRepairSitesSetsAsideOnlyBrokenSites(t *testing.T) {
	dir := t.TempDir()
	writeSite(t, dir, "p1-a.test", "ok")
	writeSite(t, dir, "p2-b.test", "BROKEN")
	writeSite(t, dir, "p3-c.test", "ssl_certificate /gone/fullchain.pem;")
	aside, err := RepairSites(context.Background(), dir, &brokenTest{dir: dir})
	if err != nil || strings.Join(aside, " ") != "p2-b.test p3-c.test" {
		t.Fatalf("aside=%v err=%v", aside, err)
	}
	for name, want := range map[string]bool{"p1-a.test.conf": true, "p2-b.test.conf": false, "p2-b.test.conf.broken": true, "p3-c.test.conf.broken": true} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s: %v, want present=%v", name, err, want)
		}
	}
}

func TestRepairSitesLeavesOtherFaultsAlone(t *testing.T) {
	for _, message := range []string{
		`nginx: [emerg] unknown directive "x" in /etc/nginx/nginx.conf:3`,
		`nginx: [emerg] open() "/etc/shared.conf" failed (2: No such file or directory)`, // two sites use it
	} {
		dir := t.TempDir()
		writeSite(t, dir, "p1-a.test", "include /etc/shared.conf;")
		writeSite(t, dir, "p2-b.test", "include /etc/shared.conf;")
		aside, err := RepairSites(context.Background(), dir, &brokenTest{dir: dir, always: message})
		if err == nil || len(aside) != 0 {
			t.Errorf("%s: aside=%v err=%v", message, aside, err)
		}
		if sites, _ := filepath.Glob(filepath.Join(dir, "*.conf")); len(sites) != 2 {
			t.Errorf("sites were touched: %v", sites)
		}
	}
}

// A deploy must not fail because of someone else's broken site.
func TestRetryAfterRepair(t *testing.T) {
	dir := t.TempDir()
	writeSite(t, dir, "p2-b.test", "BROKEN")
	runner := &brokenTest{dir: dir}
	c := HelperConfig{SitesDir: dir, Runner: runner}
	change := func() error { return runner.Run(context.Background(), "nginx", "-t") }
	if err := retryAfterRepair(context.Background(), c, change); err != nil {
		t.Fatal(err)
	}
	own := errors.New("own fault")
	if err := retryAfterRepair(context.Background(), c, func() error { return own }); !errors.Is(err, own) {
		t.Fatalf("own fault must be reported, got %v", err)
	}
}

func TestSiteMissing(t *testing.T) {
	dir := t.TempDir()
	writeSite(t, dir, "p1-a.test", "ok")
	m := &Manager{SitesDir: dir}
	if m.SiteMissing("p1-a.test") || !m.SiteMissing("p2-b.test") {
		t.Fatal("wrong answer")
	}
}

func TestLockSitesWaitsAndGivesUp(t *testing.T) {
	dir := t.TempDir()
	unlock := lockSites(dir, time.Second)
	start := time.Now()
	lockSites(dir, 200*time.Millisecond)()
	if time.Since(start) < 150*time.Millisecond {
		t.Fatal("the second caller must wait")
	}
	unlock()
	start = time.Now()
	lockSites(dir, time.Second)()
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("the lock was not released")
	}
}
