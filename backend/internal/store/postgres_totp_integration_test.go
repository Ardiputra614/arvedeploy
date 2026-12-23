package store

import (
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func TestPostgresTOTPAndGitHubLogin(t *testing.T) {
	s, ctx, _ := newTestStore(t)
	applyMigrations(t, ctx, s.pool, 1, 0)
	applyMigrations(t, ctx, s.pool, 13, 13)
	if err := s.CreateUser(ctx, &models.User{ID: "u1", Email: "u1@example.com", Status: "active", GitHubID: 7, GitHubLogin: "Octo"}); err != nil {
		t.Fatal(err)
	}
	if u, err := s.GetUserByGitHubLogin(ctx, "octo"); err != nil || u.GitHubID != 7 || u.TOTPEnabled || u.TOTPSecret != nil {
		t.Fatalf("by login: %+v %v", u, err)
	}
	if _, err := s.GetUserByGitHubLogin(ctx, ""); err != ErrNotFound {
		t.Fatalf("empty login: %v", err)
	}
	if err := s.SetUserTOTP(ctx, "u1", []byte("sealed"), true); err != nil {
		t.Fatal(err)
	}
	if u, err := s.GetUserByID(ctx, "u1"); err != nil || !u.TOTPEnabled || string(u.TOTPSecret) != "sealed" {
		t.Fatalf("after enable: %+v %v", u, err)
	}
	for _, c := range []struct {
		step int64
		want bool
	}{{100, true}, {100, false}, {99, false}, {101, true}} {
		if ok, err := s.UseTOTPStep(ctx, "u1", c.step); err != nil || ok != c.want {
			t.Fatalf("step %d: %v %v", c.step, ok, err)
		}
	}
	if err := s.SetUserTOTP(ctx, "nobody", nil, false); err != ErrNotFound {
		t.Fatalf("unknown user: %v", err)
	}
}
