package main

import (
	"context"
	"io"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/nginx"
)

// nginxSiteCommand is "arvedeploy-api nginx-site", run as root through sudo by
// the API and worker. It reads one JSON request from stdin and is the only way
// they can change nginx: the paths are fixed here and the configuration text
// is rendered from checked values.
func nginxSiteCommand(in io.Reader) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	return nginx.HandleSiteRequest(ctx, in, nginx.HelperConfig{
		SitesDir:    "/etc/nginx/arvedeploy.d",
		ReleasesDir: "/var/lib/arvedeploy/releases",
		CertRoot:    "/etc/letsencrypt/live",
		Runner:      nginx.ExecRunner{},
	})
}
