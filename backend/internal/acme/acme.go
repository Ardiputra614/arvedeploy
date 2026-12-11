// Package acme issues Let's Encrypt certificates for project domains via
// certbot and reports their expiry. It is intentionally small: nginx site
// configs already serve the HTTP-01 challenge from the configured webroot.
package acme

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/nginx"
)

// Runner executes an external command. Tests inject a fake runner.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) error
}

// ExecRunner runs the command directly, optionally through sudo -n so a
// non-root control plane can still drive certbot.
type ExecRunner struct {
	Sudo bool
}

func (r ExecRunner) Run(ctx context.Context, name string, args ...string) error {
	if r.Sudo {
		args = append([]string{"-n", name}, args...)
		name = "sudo"
	}
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // fixed binary and validated hostname
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s failed: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ErrEmailNotConfigured means no Let's Encrypt contact email is set, either
// in ARVEDEPLOY_ACME_EMAIL or in the dashboard settings.
var ErrEmailNotConfigured = errors.New("Let's Encrypt email is not set: add it in Settings > HTTPS")

// emailPattern matches what the arvedeploy-certbot wrapper accepts.
var emailPattern = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,63}$`)

// ValidEmail reports whether email is accepted as an ACME contact address.
func ValidEmail(email string) bool {
	return len(email) <= 254 && emailPattern.MatchString(email)
}

type Issuer struct {
	// Email is the fixed contact address (ARVEDEPLOY_ACME_EMAIL). When it is
	// empty, EmailFunc is asked at issuance time, so an address saved from
	// the dashboard is used without restarting the service.
	Email     string
	EmailFunc func(ctx context.Context) (string, error)
	CertRoot  string
	Webroot   string
	Bin       string
	Staging   bool
	Runner    Runner
}

// Issue requests (or renews) a certificate for hostname and returns its
// not-after time when the certificate file can be parsed.
func (i *Issuer) Issue(ctx context.Context, hostname string) (time.Time, error) {
	if err := nginx.ValidateHostname(hostname); err != nil {
		return time.Time{}, err
	}
	email, err := i.ContactEmail(ctx)
	if err != nil {
		return time.Time{}, err
	}
	bin := i.Bin
	if bin == "" {
		bin = "certbot"
	}
	webroot := i.Webroot
	if webroot == "" {
		webroot = "/var/www/certbot"
	}
	runner := i.Runner
	if runner == nil {
		runner = ExecRunner{Sudo: true}
	}
	args := []string{
		"certonly", "--webroot", "-w", webroot, "-d", hostname,
		"--non-interactive", "--agree-tos", "-m", email, "--keep-until-expiring",
	}
	if i.Staging {
		args = append(args, "--staging")
	}
	if err := runner.Run(ctx, bin, args...); err != nil {
		return time.Time{}, err
	}
	root := i.CertRoot
	if root == "" {
		root = "/etc/letsencrypt/live"
	}
	expiry, err := certificateExpiry(filepath.Join(root, hostname, "fullchain.pem"))
	if err != nil {
		// Issuance succeeded; an unreadable expiry must not mark TLS failed.
		return time.Time{}, nil
	}
	return expiry, nil
}

// ContactEmail returns the address certbot registers with, or
// ErrEmailNotConfigured when none is set.
func (i *Issuer) ContactEmail(ctx context.Context) (string, error) {
	email := strings.TrimSpace(i.Email)
	if email == "" && i.EmailFunc != nil {
		v, err := i.EmailFunc(ctx)
		if err != nil {
			return "", err
		}
		email = strings.TrimSpace(v)
	}
	if email == "" {
		return "", ErrEmailNotConfigured
	}
	return email, nil
}

func certificateExpiry(path string) (time.Time, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, err
	}
	for {
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil {
			return time.Time{}, errors.New("no certificate PEM block found")
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return time.Time{}, err
		}
		return cert.NotAfter, nil
	}
}
