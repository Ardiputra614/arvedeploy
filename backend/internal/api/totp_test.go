package api

import (
	"context"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

const testPassword = "correct-horse-battery"

func passwordServer(t *testing.T) (*Server, store.Store) {
	t.Helper()
	st := store.NewMemoryStore()
	hash, err := crypto.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateUser(context.Background(), &models.User{ID: "u1", Email: "u1@example.com", PasswordHash: hash, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	return newTestServer(t, st), st
}

func TestTwoStepLogin(t *testing.T) {
	srv, _ := passwordServer(t)
	h := srv.Router()
	login := func(code string) (int, string, *http.Cookie, string) {
		rec := doJSON(t, h, http.MethodPost, "/api/v1/auth/login", map[string]string{"email": "u1@example.com", "password": testPassword, "code": code}, nil, "")
		var out struct {
			CSRF string `json:"csrf_token"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, rec.Body.String(), sessionCookieFrom(rec), out.CSRF
	}
	status, body, cookie, csrf := login("")
	if status != http.StatusOK || !strings.Contains(body, `"totp_enabled":false`) || strings.Contains(body, "otp_secret") {
		t.Fatalf("plain login: %d %s", status, body)
	}

	if rec := doJSON(t, h, http.MethodPost, "/api/v1/auth/totp/setup", map[string]string{"password": "wrong-password"}, cookie, csrf); rec.Code != http.StatusForbidden {
		t.Fatalf("setup with a wrong password: %d", rec.Code)
	}
	rec := doJSON(t, h, http.MethodPost, "/api/v1/auth/totp/setup", map[string]string{"password": testPassword}, cookie, csrf)
	var setup struct{ Secret, URI string }
	if err := json.Unmarshal(rec.Body.Bytes(), &setup); err != nil || rec.Code != http.StatusOK || !strings.HasPrefix(setup.URI, "otpauth://totp/ARVEDEPLOY:u1@example.com?secret=") {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup.Secret)
	if err != nil {
		t.Fatal(err)
	}
	// An unconfirmed setup must not lock the owner out.
	if status, body, _, _ := login(""); status != http.StatusOK {
		t.Fatalf("login before confirming: %d %s", status, body)
	}
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/auth/totp/enable", map[string]string{"code": "000000x"}, cookie, csrf); rec.Code != http.StatusBadRequest {
		t.Fatalf("enable with a wrong code: %d", rec.Code)
	}
	now := time.Now()
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/auth/totp/enable", map[string]string{"code": crypto.TOTPCode(secret, now.Add(-30*time.Second))}, cookie, csrf); rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body.String())
	}
	if status, body, c, _ := login(""); status != http.StatusUnauthorized || c != nil || !strings.Contains(body, errTOTPRequired) {
		t.Fatalf("login without the code: %d %s", status, body)
	}
	code := crypto.TOTPCode(secret, now)
	if status, body, _, _ := login(code); status != http.StatusOK {
		t.Fatalf("login with the code: %d %s", status, body)
	}
	if status, _, c, _ := login(code); status != http.StatusUnauthorized || c != nil {
		t.Fatalf("a code must work once, got %d", status)
	}
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/auth/totp/disable", map[string]string{"password": testPassword, "code": "111"}, cookie, csrf); rec.Code != http.StatusBadRequest {
		t.Fatalf("disable with a wrong code: %d", rec.Code)
	}
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/auth/totp/disable", map[string]string{"password": testPassword, "code": crypto.TOTPCode(secret, now.Add(30*time.Second))}, cookie, csrf); rec.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", rec.Code, rec.Body.String())
	}
	if status, _, _, _ := login(""); status != http.StatusOK {
		t.Fatalf("login after disabling: %d", status)
	}
}

func TestWrongCodesAreLimitedPerAccount(t *testing.T) {
	srv, st := passwordServer(t)
	srv.LoginLimit = NewRateLimiter(1000, time.Minute)
	secret, _ := crypto.NewTOTPSecret()
	sealed, err := crypto.EncryptAESGCM(srv.MasterKey, secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetUserTOTP(context.Background(), "u1", sealed, true); err != nil {
		t.Fatal(err)
	}
	h := srv.Router()
	try := func(code string) int {
		return doJSON(t, h, http.MethodPost, "/api/v1/auth/login", map[string]string{"email": "u1@example.com", "password": testPassword, "code": code}, nil, "").Code
	}
	for i := 0; i < 5; i++ {
		if got := try("12"); got != http.StatusUnauthorized {
			t.Fatalf("try %d: %d", i, got)
		}
	}
	if got := try(crypto.TOTPCode(secret, time.Now())); got != http.StatusTooManyRequests {
		t.Fatalf("sixth try must be refused, got %d", got)
	}
}

func TestWrongPasswordsAreLimitedPerAccount(t *testing.T) {
	srv, _ := passwordServer(t)
	srv.LoginLimit = NewRateLimiter(1000, time.Minute)
	srv.PasswordFails = NewRateLimiter(3, time.Minute)
	h := srv.Router()
	try := func(email, password string) int {
		return doJSON(t, h, http.MethodPost, "/api/v1/auth/login", map[string]string{"email": email, "password": password}, nil, "").Code
	}
	// A success clears the count, so the owner's own typos never add up.
	for _, password := range []string{"x", "x", testPassword, "x", "x"} {
		try("u1@example.com", password)
	}
	if got := try("U1@example.com", "x"); got != http.StatusUnauthorized {
		t.Fatalf("third failure: %d", got)
	}
	if got := try("u1@example.com", testPassword); got != http.StatusTooManyRequests {
		t.Fatalf("expected the account to be limited, got %d", got)
	}
	// Unknown accounts behave the same, so the limit tells nothing.
	for i := 0; i < 3; i++ {
		if got := try("nobody@example.com", "x"); got != http.StatusUnauthorized {
			t.Fatalf("unknown account: %d", got)
		}
	}
	if got := try("nobody@example.com", "x"); got != http.StatusTooManyRequests {
		t.Fatalf("unknown account must be limited too, got %d", got)
	}
}

// A GitHub username that already belongs to an account here must not let a
// different GitHub account in, even while the username is still allowed.
func TestGitHubLoginRejectsReusedUsername(t *testing.T) {
	srv := newTestServer(t, store.NewMemoryStore())
	f := newFakeGitHub(t)
	withGitHub(t, srv, f)
	if _, err := srv.signInGitHubUser(context.Background(), "ghu_x"); err != nil {
		t.Fatalf("first login: %v", err)
	}
	f.userID = 666
	if _, err := srv.signInGitHubUser(context.Background(), "ghu_x"); err != errGitHubLoginNotAllowed {
		t.Fatalf("expected the new holder of the username to be refused, got %v", err)
	}
	// The original account still signs in after renaming itself.
	f.userID, f.userLogin = 4242, "octo-renamed"
	if u, err := srv.signInGitHubUser(context.Background(), "ghu_x"); err != nil || u.GitHubID != 4242 {
		t.Fatalf("renamed owner: %v %v", u, err)
	}
}
