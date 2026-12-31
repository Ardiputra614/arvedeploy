package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/nginx"
)

const sitesDir = "/etc/nginx/arvedeploy.d"

// nginxGuardCommand is "arvedeploy-api nginx-guard", run as root before nginx
// starts (deploy/systemd/nginx.conf) and by the installer. It sets aside
// project sites that would keep nginx from starting; the worker puts them
// back when they work again.
func nginxGuardCommand(out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	aside, err := nginx.Guard(ctx, sitesDir, nginx.ExecRunner{})
	for _, site := range aside {
		fmt.Fprintf(out, "set aside %s: it kept nginx from working\n", site)
	}
	return err
}

// nginxSiteCommand is "arvedeploy-api nginx-site", run as root through sudo by
// the API and worker. It reads one JSON request from stdin and is the only way
// they can change nginx: the paths are fixed here and the configuration text
// is rendered from checked values.
func nginxSiteCommand(in io.Reader) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return nginx.HandleSiteRequest(ctx, in, nginx.HelperConfig{
		SitesDir:    sitesDir,
		ReleasesDir: "/var/lib/arvedeploy/releases",
		CertRoot:    "/etc/letsencrypt/live",
		Runner:      nginx.HostRunner{},
	})
}
