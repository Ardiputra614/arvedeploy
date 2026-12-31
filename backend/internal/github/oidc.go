package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/jwks"
)

// ActionsIssuer signs the identity tokens of GitHub Actions jobs.
const ActionsIssuer = "https://token.actions.githubusercontent.com"

// ErrActionsToken is returned for a token that is not a valid, current GitHub
// Actions identity token for the expected audience.
var ErrActionsToken = errors.New("invalid GitHub Actions identity token")

// ActionsClaims identify the workflow run a token was issued to.
type ActionsClaims struct {
	Issuer      string `json:"iss"`
	Audience    string `json:"aud"`
	Repository  string `json:"repository"`
	Ref         string `json:"ref"`
	SHA         string `json:"sha"`
	EventName   string `json:"event_name"`
	WorkflowRef string `json:"workflow_ref"`
	RunID       string `json:"run_id"`
	ExpiresAt   int64  `json:"exp"`
	NotBefore   int64  `json:"nbf"`
	IssuedAt    int64  `json:"iat"`
}

// ActionsVerifier checks GitHub Actions identity (OIDC) tokens against the
// public keys GitHub publishes. No secret is shared with GitHub.
type ActionsVerifier struct {
	// JWKSURL and HTTP are replaceable in tests.
	JWKSURL string
	HTTP    *http.Client
	Now     func() time.Time

	keys jwks.KeySet
}

func (v *ActionsVerifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// Verify returns the claims of token when GitHub signed it, it is valid now,
// and it was issued for exactly this audience.
func (v *ActionsVerifier) Verify(ctx context.Context, token, audience string) (*ActionsClaims, error) {
	u := v.JWKSURL
	if u == "" {
		u = ActionsIssuer + "/.well-known/jwks"
	}
	now := v.now()
	var c ActionsClaims
	if err := v.keys.Verify(ctx, v.HTTP, u, now, token, &c); errors.Is(err, jwks.ErrToken) {
		return nil, ErrActionsToken
	} else if err != nil {
		return nil, fmt.Errorf("GitHub Actions: %w", err)
	}
	switch {
	case c.Issuer != ActionsIssuer, audience == "", c.Audience != audience:
		return nil, ErrActionsToken
	case c.ExpiresAt == 0 || now.After(time.Unix(c.ExpiresAt, 0).Add(jwks.ClockSkew)):
		return nil, fmt.Errorf("%w: expired", ErrActionsToken)
	case now.Add(jwks.ClockSkew).Before(time.Unix(max(c.NotBefore, c.IssuedAt), 0)):
		return nil, fmt.Errorf("%w: not valid yet (check the server clock)", ErrActionsToken)
	}
	return &c, nil
}
