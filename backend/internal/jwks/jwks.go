// Package jwks checks RS256 tokens against the public keys their issuer
// publishes. No secret is shared with the issuer.
package jwks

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

// ErrToken is returned for a token that is malformed or not signed by the
// issuer. Any other error means its keys could not be read.
var ErrToken = errors.New("invalid token")

const (
	keyTTL = 6 * time.Hour
	// keyRetry bounds how often an unknown key id makes the server ask the
	// issuer again, so made-up tokens cannot cause a flood of requests.
	keyRetry = 30 * time.Second
	// ClockSkew is the tolerance for the times in a token.
	ClockSkew = time.Minute
)

// KeySet caches the keys of one issuer. The zero value is ready to use.
type KeySet struct {
	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
	tried   time.Time
}

// Verify checks the signature and decodes the claims into out. Checking what
// the claims say is up to the caller.
func (s *KeySet) Verify(ctx context.Context, client *http.Client, url string, now time.Time, token string, out any) error {
	parts := strings.Split(token, ".")
	if len(token) > 16<<10 || len(parts) != 3 {
		return ErrToken
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodeSegment(parts[0], &header); err != nil || header.Alg != "RS256" || header.Kid == "" {
		return ErrToken
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return ErrToken
	}
	key, err := s.key(ctx, client, url, now, header.Kid)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig) != nil {
		return ErrToken
	}
	if err := decodeSegment(parts[1], out); err != nil {
		return ErrToken
	}
	return nil
}

func decodeSegment(seg string, out any) error {
	b, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (s *KeySet) key(ctx context.Context, client *http.Client, url string, now time.Time, kid string) (*rsa.PublicKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, known := s.keys[kid]
	if known && now.Sub(s.fetched) < keyTTL {
		return k, nil
	}
	if now.Sub(s.tried) >= keyRetry {
		s.tried = now
		keys, err := fetchKeys(ctx, client, url)
		if err == nil {
			s.keys, s.fetched = keys, now
			k, known = keys[kid]
		} else if !known {
			return nil, fmt.Errorf("read the signing keys: %w", err)
		}
		// With the issuer briefly unreachable a key seen before stays usable.
	}
	if !known {
		return nil, ErrToken
	}
	return k, nil
}

func fetchKeys(ctx context.Context, client *http.Client, url string) (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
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
