package acme

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestIssueUsesEmailFromSettings(t *testing.T) {
	runner := &fakeRunner{}
	issuer := &Issuer{
		EmailFunc: func(context.Context) (string, error) { return "owner@example.com", nil },
		CertRoot:  t.TempDir(),
		Runner:    runner,
	}
	if _, err := issuer.Issue(context.Background(), "app.example.com"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(strings.Join(runner.args, " "), "-m owner@example.com") {
		t.Fatalf("expected the saved email to be used, got %v", runner.args)
	}
}

func TestEnvEmailWinsOverSettings(t *testing.T) {
	issuer := &Issuer{
		Email:     "env@example.com",
		EmailFunc: func(context.Context) (string, error) { return "owner@example.com", nil },
	}
	got, err := issuer.ContactEmail(context.Background())
	if err != nil || got != "env@example.com" {
		t.Fatalf("expected env email, got %q, %v", got, err)
	}
}

func TestIssueWithoutAnyEmailSkipsCertbot(t *testing.T) {
	runner := &fakeRunner{}
	issuer := &Issuer{
		EmailFunc: func(context.Context) (string, error) { return "", nil },
		Runner:    runner,
	}
	_, err := issuer.Issue(context.Background(), "app.example.com")
	if !errors.Is(err, ErrEmailNotConfigured) {
		t.Fatalf("expected ErrEmailNotConfigured, got %v", err)
	}
	if runner.called {
		t.Fatal("certbot must not run without an email")
	}
}

func TestValidEmail(t *testing.T) {
	for _, ok := range []string{"ops@example.com", "a.b+c@sub.example.co.id"} {
		if !ValidEmail(ok) {
			t.Errorf("expected %q to be valid", ok)
		}
	}
	for _, bad := range []string{"", "ops", "ops@", "@example.com", "ops@example", "a b@example.com", "ops@example.com\n", "o'ps@example.com", strings.Repeat("a", 250) + "@example.com"} {
		if ValidEmail(bad) {
			t.Errorf("expected %q to be rejected", bad)
		}
	}
}
