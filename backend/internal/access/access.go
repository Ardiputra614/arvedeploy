// Package access checks that a request came through Cloudflare Access. With
// the panel behind a Cloudflare Tunnel, nginx asks this for every request, so
// a removed or misconfigured Access application closes the panel instead of
// opening it to everyone.
package access

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/jwks"
)

// Header carries the token Cloudflare adds to each request it let through.
const Header = "Cf-Access-Jwt-Assertion"

var (
	teamRegex = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.cloudflareaccess\.com$`)
	audRegex  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Verifier accepts the tokens of one Access application.
type Verifier struct {
	Team string // e.g. example.cloudflareaccess.com
	AUD  string // the application's audience tag

	// Replaceable in tests.
	CertsURL string
	HTTP     *http.Client
	Now      func() time.Time

	keys jwks.KeySet

	mu     sync.Mutex
	status Status
}

// Status tells "arvedeploy panel tunnel" whether a login through Access has
// reached the panel since the API started.
type Status struct {
	Configured bool   `json:"configured"`
	LastOK     int64  `json:"last_ok"` // Unix seconds, 0 for never
	LastError  string `json:"last_error,omitempty"`
}

// Validate reports settings that can never match a token. Both empty is fine:
// Access is not in use, and Check refuses everything.
func Validate(team, aud string) error {
	if team == "" && aud == "" {
		return nil
	}
	if !teamRegex.MatchString(team) || !audRegex.MatchString(aud) {
		return errors.New("ARVEDEPLOY_ACCESS_TEAM must be NAME.cloudflareaccess.com and ARVEDEPLOY_ACCESS_AUD the application's 64 character audience tag")
	}
	return nil
}

func (v *Verifier) configured() bool { return v.Team != "" && v.AUD != "" }

// Check returns nil when token is a current one for this application.
func (v *Verifier) Check(ctx context.Context, token string) error {
	err := v.check(ctx, token)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err == nil {
		v.status.LastOK, v.status.LastError = v.now().Unix(), ""
	} else {
		v.status.LastError = err.Error()
	}
	return err
}

// Status returns the outcome of the latest checks.
func (v *Verifier) Status() Status {
	v.mu.Lock()
	defer v.mu.Unlock()
	st := v.status
	st.Configured = v.configured()
	return st
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

func (v *Verifier) check(ctx context.Context, token string) error {
	if !v.configured() {
		return errors.New("Cloudflare Access is not set up on this server")
	}
	if token == "" {
		return errors.New("the request did not come through Cloudflare Access")
	}
	issuer := "https://" + v.Team
	u := v.CertsURL
	if u == "" {
		u = issuer + "/cdn-cgi/access/certs"
	}
	var c struct {
		Issuer    string   `json:"iss"`
		Audience  []string `json:"aud"`
		ExpiresAt int64    `json:"exp"`
		NotBefore int64    `json:"nbf"`
	}
	now := v.now()
	if err := v.keys.Verify(ctx, v.HTTP, u, now, token, &c); err != nil {
		return fmt.Errorf("Cloudflare Access: %w", err)
	}
	forUs := false
	for _, aud := range c.Audience {
		forUs = forUs || aud == v.AUD
	}
	switch {
	case c.Issuer != issuer || !forUs:
		return errors.New("the token is for another Cloudflare Access application")
	case c.ExpiresAt == 0 || now.After(time.Unix(c.ExpiresAt, 0).Add(jwks.ClockSkew)):
		return errors.New("the Cloudflare Access login has expired")
	case now.Add(jwks.ClockSkew).Before(time.Unix(c.NotBefore, 0)):
		return errors.New("the token is not valid yet (check the server clock)")
	}
	return nil
}
