package github

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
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

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
	tried   time.Time
}

const (
	jwksTTL = 6 * time.Hour
	// jwksRetry bounds how often an unknown key id makes the server ask GitHub
	// again, so made-up tokens cannot cause a flood of requests.
	jwksRetry = 30 * time.Second
	clockSkew = time.Minute
)

func (v *ActionsVerifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// Verify returns the claims of token when GitHub signed it, it is valid now,
// and it was issued for exactly this audience.
func (v *ActionsVerifier) Verify(ctx context.Context, token, audience string) (*ActionsClaims, error) {
	parts := strings.Split(token, ".")
	if len(token) > 16<<10 || len(parts) != 3 {
		return nil, ErrActionsToken
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodeSegment(parts[0], &header); err != nil || header.Alg != "RS256" || header.Kid == "" {
		return nil, ErrActionsToken
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, ErrActionsToken
	}
	key, err := v.key(ctx, header.Kid)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig) != nil {
		return nil, ErrActionsToken
	}
	var c ActionsClaims
	if err := decodeSegment(parts[1], &c); err != nil {
		return nil, ErrActionsToken
	}
	now := v.now()
	switch {
	case c.Issuer != ActionsIssuer, audience == "", c.Audience != audience:
		return nil, ErrActionsToken
	case c.ExpiresAt == 0 || now.After(time.Unix(c.ExpiresAt, 0).Add(clockSkew)):
		return nil, fmt.Errorf("%w: expired", ErrActionsToken)
	case now.Add(clockSkew).Before(time.Unix(max(c.NotBefore, c.IssuedAt), 0)):
		return nil, fmt.Errorf("%w: not valid yet (check the server clock)", ErrActionsToken)
	}
	return &c, nil
}

func decodeSegment(seg string, out any) error {
	b, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (v *ActionsVerifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	k, known := v.keys[kid]
	if known && now.Sub(v.fetched) < jwksTTL {
		return k, nil
	}
	if now.Sub(v.tried) >= jwksRetry {
		v.tried = now
		keys, err := v.fetchKeys(ctx)
		if err == nil {
			v.keys, v.fetched = keys, now
			k, known = keys[kid]
		} else if !known {
			return nil, fmt.Errorf("read GitHub's signing keys: %w", err)
		}
		// With GitHub briefly unreachable a key seen before stays usable.
	}
	if !known {
		return nil, ErrActionsToken
	}
	return k, nil
}

func (v *ActionsVerifier) fetchKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	u := v.JWKSURL
	if u == "" {
		u = ActionsIssuer + "/.well-known/jwks"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	client := v.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return nil, err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Kid == "" {
			continue
		}
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)
		if errN != nil || errE != nil || len(n) < 256 || len(e) == 0 || len(e) > 4 {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(keys) == 0 {
		return nil, errors.New("no usable keys")
	}
	return keys, nil
}
