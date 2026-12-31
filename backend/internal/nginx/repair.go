package nginx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// brokenSuffix is added to a site file that keeps nginx from working. nginx
// reads only *.conf, so the file stays for a look but counts no more.
const brokenSuffix = ".broken"

var (
	errorPlaceRegex = regexp.MustCompile(` in (/[^\s:]+):\d+`)
	quotedPathRegex = regexp.MustCompile(`"(/[^"]+)"`)
)

// RepairSites makes "nginx -t" pass by setting aside the project sites that
// break it, one by one, and returns their names. nginx reads all sites or
// none: without this, one site with a missing certificate stops every site at
// the next restart and blocks every deploy until then.
//
// Only files in sitesDir are touched. When something else is wrong, the error
// is returned and nothing else happens.
func RepairSites(ctx context.Context, sitesDir string, runner CommandRunner) ([]string, error) {
	var aside []string
	for {
		testErr := runner.Run(ctx, "nginx", "-t")
		if testErr == nil {
			return aside, nil
		}
		site := siteAtFault(sitesDir, testErr.Error())
		if site == "" {
			return aside, testErr
		}
		path := filepath.Join(sitesDir, site+".conf")
		if err := os.Rename(path, path+brokenSuffix); err != nil {
			return aside, fmt.Errorf("set aside %s: %w", site, err)
		}
		aside = append(aside, site)
	}
}

// lockSites keeps two root helpers from judging each other's half-done
// change. It gives up waiting after a while: the guard runs while nginx is
// starting, and a helper may at that moment be waiting for nginx.
func lockSites(sitesDir string, wait time.Duration) (unlock func()) {
	dir, err := os.Open(sitesDir)
	if err != nil {
		return func() {}
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(50 * time.Millisecond) {
		if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil || time.Now().After(deadline) {
			return func() { _ = dir.Close() }
		}
	}
}

// Guard is RepairSites for the moment nginx starts.
func Guard(ctx context.Context, sitesDir string, runner CommandRunner) ([]string, error) {
	defer lockSites(sitesDir, 5*time.Second)()
	return RepairSites(ctx, sitesDir, runner)
}

// siteAtFault finds the project site an nginx error is about: the file it
// names, or the site that uses the file it names (a certificate, or a file
// included by one site only).
func siteAtFault(sitesDir, message string) string {
	var paths []string
	for _, m := range errorPlaceRegex.FindAllStringSubmatch(message, -1) {
		paths = append(paths, m[1])
	}
	for _, m := range quotedPathRegex.FindAllStringSubmatch(message, -1) {
		paths = append(paths, m[1])
	}
	sites, err := filepath.Glob(filepath.Join(sitesDir, "*.conf"))
	if err != nil {
		return ""
	}
	for _, path := range paths {
		for _, site := range sites {
			if path == site {
				return strings.TrimSuffix(filepath.Base(site), ".conf")
			}
		}
	}
	for _, path := range paths {
		found := ""
		for _, site := range sites {
			raw, err := os.ReadFile(site)
			if err != nil {
				continue
			}
			text := string(raw)
			if !strings.Contains(text, path) && !strings.Contains(text, "include "+filepath.Dir(path)+"/*.conf;") {
				continue
			}
			if found != "" {
				found = "" // shared by several sites: not one site's fault
				break
			}
			found = strings.TrimSuffix(filepath.Base(site), ".conf")
		}
		if found != "" {
			return found
		}
	}
	return ""
}

// SiteMissing reports whether siteName has no active configuration, for
// example because it was set aside.
func (m *Manager) SiteMissing(siteName string) bool {
	if m.SitesDir == "" || !siteNameRegex.MatchString(siteName) {
		return false
	}
	_, err := os.Stat(filepath.Join(m.SitesDir, siteName+".conf"))
	return errors.Is(err, os.ErrNotExist)
}
