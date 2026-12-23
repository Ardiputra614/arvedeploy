package crypto

import (
	"testing"
	"time"
)

// RFC 6238 appendix B, SHA-1, last six digits.
func TestTOTPMatchesRFC6238(t *testing.T) {
	secret := []byte("12345678901234567890")
	for unix, want := range map[int64]string{
		59: "287082", 1111111109: "081804", 1111111111: "050471",
		1234567890: "005924", 2000000000: "279037", 20000000000: "353130",
	} {
		if got := TOTPCode(secret, time.Unix(unix, 0)); got != want {
			t.Errorf("code at %d = %s, want %s", unix, got, want)
		}
	}
}

func TestVerifyTOTPWindow(t *testing.T) {
	secret, err := NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	for _, d := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
		step, ok := VerifyTOTP(secret, TOTPCode(secret, now.Add(d)), now)
		if !ok || step != now.Add(d).Unix()/30 {
			t.Errorf("code %v away: step %d ok %v", d, step, ok)
		}
	}
	for _, code := range []string{"", "12345", "abcdef", TOTPCode(secret, now.Add(5*time.Minute))} {
		if _, ok := VerifyTOTP(secret, code, now); ok {
			t.Errorf("code %q must be refused", code)
		}
	}
	if _, ok := VerifyTOTP(nil, totpCode(nil, now.Unix()/30), now); ok {
		t.Error("an empty secret must never verify")
	}
}
