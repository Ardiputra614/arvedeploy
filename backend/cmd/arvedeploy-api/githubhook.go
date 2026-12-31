package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/github"
)

// githubHookCommand is used by "arvedeploy panel tunnel" to move the GitHub
// App's webhook along with the panel:
//
//	arvedeploy-api github-hook           print the current address
//	arvedeploy-api github-hook URL       change it
//
// It reads the same ARVEDEPLOY_GITHUB_* variables as the API.
func githubHookCommand(args []string, out io.Writer) error {
	id, err := strconv.ParseInt(os.Getenv("ARVEDEPLOY_GITHUB_APP_ID"), 10, 64)
	if err != nil {
		return errors.New("no GitHub App is connected")
	}
	pem, err := os.ReadFile(os.Getenv("ARVEDEPLOY_GITHUB_APP_PRIVATE_KEY_FILE"))
	if err != nil {
		return err
	}
	key, err := github.ParseAppPrivateKey(pem)
	if err != nil {
		return err
	}
	app := &github.App{ID: id, PrivateKey: key, Client: github.New(os.Getenv("ARVEDEPLOY_GITHUB_API_URL"))}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if len(args) == 0 {
		current, err := app.WebhookURL(ctx)
		if err == nil {
			fmt.Fprintln(out, current)
		}
		return err
	}
	u, err := url.Parse(args[0])
	if len(args) != 1 || err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("usage: github-hook [URL]")
	}
	secret := os.Getenv("ARVEDEPLOY_GITHUB_APP_WEBHOOK_SECRET")
	if secret == "" {
		secret = os.Getenv("ARVEDEPLOY_WEBHOOK_SECRET")
	}
	return app.SetWebhookURL(ctx, args[0], secret)
}
