package build

import (
	"strings"
	"testing"
)

// GitHub App installation tokens are ~520-character JWTs (ghs_APPID_JWT)
// since the stateless format rollout; legacy tokens are 40 characters.
func TestValidTokenAcceptsStatelessInstallationTokens(t *testing.T) {
	stateless := "ghs_123456_" + strings.Repeat("eyJhbGciOiJSUzI1NiJ9", 5) + "." + strings.Repeat("eyJpc3MiOjEyM30", 20) + "." + strings.Repeat("sig-_", 30)
	if len(stateless) < 500 {
		t.Fatalf("test token too short: %d", len(stateless))
	}
	for _, tok := range []string{"ghs_" + strings.Repeat("a", 36), stateless, "ghp_" + strings.Repeat("Z", 36)} {
		if !validToken(tok) {
			t.Fatalf("rejected valid token of length %d", len(tok))
		}
	}
	for _, tok := range []string{"short", "ghs_abc def" + strings.Repeat("x", 30), strings.Repeat("a", 5000)} {
		if validToken(tok) {
			t.Fatalf("accepted invalid token %q", tok[:10])
		}
	}
}
