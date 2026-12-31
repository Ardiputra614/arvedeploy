package access

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sign(t *testing.T, key *rsa.PrivateKey, alg string, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]any{"alg": alg, "kid": "k1"})
	c, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	d := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestVerifier(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	certs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	defer certs.Close()
	now := time.Now()
	aud, team := strings.Repeat("a1", 32), "example.cloudflareaccess.com"
	claims := func(change map[string]any) map[string]any {
		c := map[string]any{"iss": "https://" + team, "aud": []string{aud}, "exp": now.Add(time.Hour).Unix(), "nbf": now.Unix(), "email": "a@example.com"}
		for k, v := range change {
			c[k] = v
		}
		return c
	}
	v := &Verifier{Team: team, AUD: aud, CertsURL: certs.URL, Now: func() time.Time { return now }}
	for name, token := range map[string]string{
		"missing":       "",
		"garbage":       "a.b.c",
		"other key":     sign(t, other, "RS256", claims(nil)),
		"no signature":  strings.Join(append(strings.Split(sign(t, key, "none", claims(nil)), ".")[:2], ""), "."),
		"other app":     sign(t, key, "RS256", claims(map[string]any{"aud": []string{strings.Repeat("b2", 32)}})),
		"other team":    sign(t, key, "RS256", claims(map[string]any{"iss": "https://evil.cloudflareaccess.com"})),
		"expired":       sign(t, key, "RS256", claims(map[string]any{"exp": now.Add(-time.Hour).Unix()})),
		"no expiry":     sign(t, key, "RS256", claims(map[string]any{"exp": 0})),
		"not valid yet": sign(t, key, "RS256", claims(map[string]any{"nbf": now.Add(time.Hour).Unix()})),
	} {
		if v.Check(context.Background(), token) == nil {
			t.Errorf("%s: must be refused", name)
		}
	}
	if st := v.Status(); st.LastOK != 0 || st.LastError == "" || !st.Configured {
		t.Fatalf("status after refusals: %+v", st)
	}
	good := sign(t, key, "RS256", claims(nil))
	if err := v.Check(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	if st := v.Status(); st.LastOK != now.Unix() || st.LastError != "" {
		t.Fatalf("status after a login: %+v", st)
	}
	// Without settings nothing passes, not even a valid token.
	if (&Verifier{CertsURL: certs.URL}).Check(context.Background(), good) == nil {
		t.Fatal("an unconfigured verifier must refuse")
	}
}

func TestValidate(t *testing.T) {
	aud := strings.Repeat("a", 64)
	for _, bad := range [][2]string{{"example.cloudflareaccess.com", ""}, {"", aud}, {"evil.com", aud}, {"a.b.cloudflareaccess.com", aud}, {"example.cloudflareaccess.com", "zz"}} {
		if Validate(bad[0], bad[1]) == nil {
			t.Errorf("%v must be refused", bad)
		}
	}
	if Validate("", "") != nil || Validate("example.cloudflareaccess.com", aud) != nil {
		t.Error("valid settings refused")
	}
}
