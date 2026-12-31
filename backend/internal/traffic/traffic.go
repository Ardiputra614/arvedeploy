// Package traffic applies the runtime-side traffic switch for a release:
// the static `current` symlink plus per-domain nginx site configuration.
package traffic

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/nginx"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

// Switcher implements the worker TrafficSwitcher interface and is also used by
// the API for native rollbacks and new-domain provisioning.
type Switcher struct {
	Runtime  *runtime.Manager
	Nginx    *nginx.Manager
	Store    store.Store
	SSLMode  string // auto | manual | off
	CertRoot string
}

func (s *Switcher) Switch(ctx context.Context, project *models.Project, release *models.Release) error {
	if project == nil || release == nil {
		return errors.New("project and release are required")
	}
	if s.Runtime == nil {
		return errors.New("runtime manager is not configured")
	}
	if project.Preset == models.PresetReactStatic {
		if _, err := s.Runtime.SwitchStaticSymlink(project.ID, release.ArtifactPath); err != nil {
			return fmt.Errorf("switch static symlink: %w", err)
		}
	}
	return s.ApplySites(ctx, project, release)
}

func (s *Switcher) Revert(ctx context.Context, project *models.Project, previous *models.Release) error {
	if previous == nil {
		return nil
	}
	if s.Runtime == nil {
		return errors.New("runtime manager is not configured")
	}
	if project.Preset == models.PresetReactStatic {
		if _, err := s.Runtime.SwitchStaticSymlink(project.ID, previous.ArtifactPath); err != nil {
			return fmt.Errorf("revert static symlink: %w", err)
		}
	}
	return s.ApplySites(ctx, project, previous)
}

// Clear removes traffic configuration for a project. It is used when the very
// first release fails after traffic was switched and there is no previous
// release to revert to, so nginx never keeps pointing at a dead release.
func (s *Switcher) Clear(ctx context.Context, project *models.Project) error {
	if project == nil {
		return errors.New("project is required")
	}
	if s.Runtime == nil {
		return errors.New("runtime manager is not configured")
	}
	if project.Preset == models.PresetReactStatic {
		if err := s.Runtime.ClearStaticSymlink(project.ID); err != nil {
			return fmt.Errorf("clear static symlink: %w", err)
		}
	}
	return s.RemoveSites(ctx, project)
}

// RemoveDomain removes the nginx site for a single hostname.
func (s *Switcher) RemoveDomain(ctx context.Context, project *models.Project, hostname string) error {
	if s.Nginx == nil || project == nil {
		return nil
	}
	return s.Nginx.RemoveSiteConfig(ctx, project.ID+"-"+hostname)
}

// RemoveSites removes every nginx site belonging to a project.
func (s *Switcher) RemoveSites(ctx context.Context, project *models.Project) error {
	if s.Nginx == nil || s.Store == nil || project == nil {
		return nil
	}
	domains, err := s.Store.ListDomains(ctx, project.ID)
	if err != nil {
		return fmt.Errorf("list domains: %w", err)
	}
	for _, domain := range domains {
		siteName := project.ID + "-" + domain.Hostname
		if err := s.Nginx.RemoveSiteConfig(ctx, siteName); err != nil {
			return fmt.Errorf("remove nginx site for %s: %w", domain.Hostname, err)
		}
	}
	return nil
}

// ApplySites writes/reloads one nginx site per project domain. It is a no-op
// when nginx is not configured, which keeps unit tests and development setups
// usable without a host nginx.
func (s *Switcher) ApplySites(ctx context.Context, project *models.Project, release *models.Release) error {
	if s.Nginx == nil || s.Store == nil {
		return nil
	}
	domains, err := s.Store.ListDomains(ctx, project.ID)
	if err != nil {
		return fmt.Errorf("list domains: %w", err)
	}
	if len(domains) == 0 && project.Preset != models.PresetReactStatic {
		return fmt.Errorf("native release for %s requires at least one configured domain", project.ID)
	}
	// Read the flag now: a deploy holds a copy of the project loaded before
	// the build, and maintenance may have been switched since.
	maintenance := project.Maintenance
	if len(domains) > 0 {
		current, err := s.Store.GetProject(ctx, project.ID)
		switch {
		case err == nil:
			maintenance = current.Maintenance
		case !errors.Is(err, store.ErrNotFound):
			return fmt.Errorf("read maintenance mode: %w", err)
		}
	}
	for _, domain := range domains {
		cfg := nginx.SiteConfig{Hostname: domain.Hostname, Maintenance: maintenance}
		if project.Preset == models.PresetReactStatic {
			cfg.IsStatic = true
			cfg.StaticRoot = filepath.Join(s.Runtime.ReleasesDir, project.ID, "current")
		} else {
			if release == nil || release.Port <= 0 {
				return fmt.Errorf("release for %s has no port", project.ID)
			}
			cfg.UpstreamURL = fmt.Sprintf("http://127.0.0.1:%d", release.Port)
		}
		if s.SSLMode != "off" {
			cert, key := s.certPaths(domain.Hostname)
			if fileExists(cert) && fileExists(key) {
				cfg.EnableTLS = true
				cfg.SSLCertPath = cert
				cfg.SSLKeyPath = key
			}
		}
		siteName := project.ID + "-" + domain.Hostname
		if err := s.Nginx.ApplySiteConfig(ctx, siteName, cfg); err != nil {
			return fmt.Errorf("apply nginx site for %s: %w", domain.Hostname, err)
		}
	}
	return nil
}

// SitesMissing reports whether a domain of the project has no nginx site.
func (s *Switcher) SitesMissing(ctx context.Context, project *models.Project) (bool, error) {
	if s.Nginx == nil || s.Store == nil {
		return false, nil
	}
	domains, err := s.Store.ListDomains(ctx, project.ID)
	if err != nil {
		return false, fmt.Errorf("list domains: %w", err)
	}
	for _, domain := range domains {
		if s.Nginx.SiteMissing(project.ID + "-" + domain.Hostname) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Switcher) certPaths(hostname string) (string, string) {
	return CertificatePaths(s.CertRoot, hostname)
}

// CertificatePaths returns the fullchain and private key paths certbot uses
// for hostname under root (default /etc/letsencrypt/live).
func CertificatePaths(root, hostname string) (string, string) {
	if root == "" {
		root = "/etc/letsencrypt/live"
	}
	base := filepath.Join(root, hostname)
	return filepath.Join(base, "fullchain.pem"), filepath.Join(base, "privkey.pem")
}

// ErrCertificateUnreadable means a certificate may exist but the ARVEDEPLOY
// service user cannot reach it, so the site cannot be switched to HTTPS.
// certbot keeps /etc/letsencrypt/live and archive at mode 0700; the installer
// and the certbot wrapper grant the arvedeploy user traverse access.
var ErrCertificateUnreadable = errors.New("ARVEDEPLOY cannot reach the certificate files in /etc/letsencrypt (permission denied); run `sudo arvedeploy update`, or `sudo setfacl -m u:arvedeploy:x /etc/letsencrypt/live /etc/letsencrypt/archive`")

// CheckCertificate reports whether the certificate for hostname can be
// served: nil when both files exist, ErrCertificateUnreadable when the
// service user may not look at them, and the stat error otherwise.
func CheckCertificate(root, hostname string) error {
	cert, key := CertificatePaths(root, hostname)
	for _, path := range []string{cert, key} {
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrPermission) {
			return ErrCertificateUnreadable
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
	}
	return nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
