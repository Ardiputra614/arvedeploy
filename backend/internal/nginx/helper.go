package nginx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The API and worker run as an unprivileged user that must not be able to
// write nginx configuration: nginx reads it as root, so whoever writes it can
// make nginx open or serve files the service account cannot. They send a
// SiteRequest to a root helper instead. The request holds only plain values;
// the helper checks each one and renders the configuration itself.

// SiteRequest asks the root helper to write or remove one project domain.
type SiteRequest struct {
	Op          string `json:"op"` // apply | remove
	ProjectID   string `json:"project_id"`
	Hostname    string `json:"hostname"`
	Static      bool   `json:"static,omitempty"`
	Port        int    `json:"port,omitempty"`
	TLS         bool   `json:"tls,omitempty"`
	Maintenance bool   `json:"maintenance,omitempty"`
}

const (
	helperBinary   = "/opt/arvedeploy/arvedeploy-api"
	maxRequestSize = 4096
	// App processes get a port in this range (see runtime.Manager).
	minAppPort = 30000
	maxAppPort = 39999
)

var helperProjectRegex = regexp.MustCompile(`^proj_[0-9a-f]{1,64}$`)

// HelperFunc delivers a request to the root helper.
type HelperFunc func(ctx context.Context, req SiteRequest) error

func sudoHelper(ctx context.Context, req SiteRequest) error {
	input, err := json.Marshal(req)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "sudo", "-n", helperBinary, "nginx-site")
	cmd.Stdin = bytes.NewReader(input)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("nginx helper: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func splitSiteName(siteName string) (projectID, hostname string, err error) {
	projectID, hostname, ok := strings.Cut(siteName, "-")
	if !ok {
		return "", "", errors.New("invalid site name")
	}
	return projectID, hostname, nil
}

func (m *Manager) applyWithHelper(ctx context.Context, siteName string, cfg SiteConfig) error {
	projectID, hostname, err := splitSiteName(siteName)
	if err != nil {
		return err
	}
	if hostname != cfg.Hostname {
		return errors.New("site name does not match the hostname")
	}
	req := SiteRequest{
		Op: "apply", ProjectID: projectID, Hostname: hostname,
		Static: cfg.IsStatic, TLS: cfg.EnableTLS, Maintenance: cfg.Maintenance,
	}
	if !cfg.IsStatic {
		match := upstreamRegex.FindStringSubmatch(cfg.UpstreamURL)
		if match == nil {
			return errors.New("invalid upstream url")
		}
		if req.Port, err = strconv.Atoi(match[2]); err != nil {
			return err
		}
	}
	return m.Helper(ctx, req)
}

func (m *Manager) removeWithHelper(ctx context.Context, siteName string) error {
	projectID, hostname, err := splitSiteName(siteName)
	if err != nil {
		return err
	}
	return m.Helper(ctx, SiteRequest{Op: "remove", ProjectID: projectID, Hostname: hostname})
}

// HelperConfig holds the paths the root side works with. They are fixed in
// the helper command, never taken from the request or its environment.
type HelperConfig struct {
	SitesDir    string
	ReleasesDir string
	CertRoot    string
	Runner      CommandRunner
}

// HandleSiteRequest is the root side: it validates one JSON request from in,
// renders the site, tests nginx, and reloads it (rolling back on failure).
func HandleSiteRequest(ctx context.Context, in io.Reader, c HelperConfig) error {
	raw, err := io.ReadAll(io.LimitReader(in, maxRequestSize+1))
	if err != nil {
		return err
	}
	if len(raw) > maxRequestSize {
		return errors.New("request is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var req SiteRequest
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("invalid request: %w", err)
	}
	if !helperProjectRegex.MatchString(req.ProjectID) {
		return errors.New("invalid project id")
	}
	if err := ValidateHostname(req.Hostname); err != nil {
		return err
	}
	defer lockSites(c.SitesDir, 45*time.Second)()
	siteName := req.ProjectID + "-" + req.Hostname
	m := &Manager{SitesDir: c.SitesDir, Runner: c.Runner}
	switch req.Op {
	case "remove":
		return retryAfterRepair(ctx, c, func() error { return m.RemoveSiteConfig(ctx, siteName) })
	case "apply":
	default:
		return errors.New("op must be apply or remove")
	}
	cfg := SiteConfig{Hostname: req.Hostname, Maintenance: req.Maintenance}
	if req.Static {
		cfg.IsStatic = true
		cfg.StaticRoot = filepath.Join(c.ReleasesDir, req.ProjectID, "current")
	} else {
		if req.Port < minAppPort || req.Port > maxAppPort {
			return fmt.Errorf("port must be %d-%d", minAppPort, maxAppPort)
		}
		cfg.UpstreamURL = fmt.Sprintf("http://127.0.0.1:%d", req.Port)
	}
	if req.TLS {
		dir := filepath.Join(c.CertRoot, req.Hostname)
		cfg.EnableTLS = true
		cfg.SSLCertPath = filepath.Join(dir, "fullchain.pem")
		cfg.SSLKeyPath = filepath.Join(dir, "privkey.pem")
		for _, path := range []string{cfg.SSLCertPath, cfg.SSLKeyPath} {
			if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
				return fmt.Errorf("no certificate for %s", req.Hostname)
			}
		}
	}
	return retryAfterRepair(ctx, c, func() error { return m.ApplySiteConfig(ctx, siteName, cfg) })
}

// retryAfterRepair runs change again when it failed only because another site
// was broken already: that one is set aside, not this one held up.
func retryAfterRepair(ctx context.Context, c HelperConfig, change func() error) error {
	err := change()
	if err == nil {
		return nil
	}
	// The failed change was rolled back, so what is still broken was before.
	if aside, repairErr := RepairSites(ctx, c.SitesDir, c.Runner); repairErr != nil || len(aside) == 0 {
		return err
	}
	return change()
}
