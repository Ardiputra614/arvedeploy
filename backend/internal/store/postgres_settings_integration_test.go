package store

import (
	"errors"
	"testing"
)

func TestPostgresSettings(t *testing.T) {
	s, ctx, _ := newTestStore(t)
	applyMigrations(t, ctx, s.pool, 1, 0)
	// The installer re-runs every migration; 009 must be idempotent.
	applyMigrations(t, ctx, s.pool, 9, 9)

	if _, err := s.GetSetting(ctx, SettingACMEEmail); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if email, source, err := ACMEEmail(ctx, s, ""); err != nil || email != "" || source != "" {
		t.Fatalf("expected no email, got %q %q %v", email, source, err)
	}
	if err := s.SetSetting(ctx, SettingACMEEmail, "owner@example.com", "u1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting(ctx, SettingACMEEmail, "new@example.com", "u2"); err != nil {
		t.Fatal(err)
	}
	if email, source, err := ACMEEmail(ctx, s, ""); err != nil || email != "new@example.com" || source != "dashboard" {
		t.Fatalf("expected the saved email, got %q %q %v", email, source, err)
	}
	if email, source, _ := ACMEEmail(ctx, s, "env@example.com"); email != "env@example.com" || source != "env" {
		t.Fatalf("env email must win, got %q %q", email, source)
	}
}
