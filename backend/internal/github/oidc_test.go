package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func signJWT(t *testing.T, key *rsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(header)
	c, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	d := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestActionsVerifier(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	fetches := 0
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches++
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	defer jwks.Close()
	now := time.Now()
	v := &ActionsVerifier{JWKSURL: jwks.URL, Now: func() time.Time { return now }}
	hdr := map[string]any{"alg": "RS256", "kid": "k1"}
	claims := func(change map[string]any) map[string]any {
		c := map[string]any{
			"iss": ActionsIssuer, "aud": "arvedeploy:p1", "repository": "acme/web",
			"exp": now.Add(5 * time.Minute).Unix(), "nbf": now.Add(-time.Minute).Unix(), "iat": now.Unix(),
		}
		for k, val := range change {
			c[k] = val
		}
		return c
	}
	good := signJWT(t, key, hdr, claims(nil))
	got, err := v.Verify(context.Background(), good, "arvedeploy:p1")
	if err != nil || got.Repository != "acme/web" {
		t.Fatalf("valid token rejected: %+v %v", got, err)
	}
	parts := strings.Split(good, ".")
	forged, _ := json.Marshal(claims(map[string]any{"repository": "evil/web"}))
	bad := map[string]string{
		"other audience":  signJWT(t, key, hdr, claims(map[string]any{"aud": "arvedeploy:p2"})),
		"other issuer":    signJWT(t, key, hdr, claims(map[string]any{"iss": "https://evil.example"})),
		"expired":         signJWT(t, key, hdr, claims(map[string]any{"exp": now.Add(-2 * time.Minute).Unix()})),
		"no expiry":       signJWT(t, key, hdr, claims(map[string]any{"exp": 0})),
		"not valid yet":   signJWT(t, key, hdr, claims(map[string]any{"nbf": now.Add(5 * time.Minute).Unix()})),
		"wrong key":       signJWT(t, other, hdr, claims(nil)),
		"unknown key id":  signJWT(t, key, map[string]any{"alg": "RS256", "kid": "k2"}, claims(nil)),
		"alg none":        signJWT(t, key, map[string]any{"alg": "none", "kid": "k1"}, claims(nil)),
		"changed payload": parts[0] + "." + base64.RawURLEncoding.EncodeToString(forged) + "." + parts[2],
		"no signature":    parts[0] + "." + parts[1] + ".",
		"garbage":         "a.b.c",
		"empty":           "",
	}
	for name, tok := range bad {
		if _, err := v.Verify(context.Background(), tok, "arvedeploy:p1"); !errors.Is(err, ErrActionsToken) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if fetches != 1 {
		t.Errorf("made-up key ids caused %d key downloads, want 1", fetches)
	}
}
