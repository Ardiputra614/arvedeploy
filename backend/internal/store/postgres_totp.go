package store

import (
	"context"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func (s *PostgresStore) GetUserByGitHubLogin(ctx context.Context, login string) (*models.User, error) {
	if login == "" {
		return nil, ErrNotFound
	}
	const q = `SELECT id, email, password_hash, status, COALESCE(github_id, 0), github_login, created_at, totp_secret, totp_enabled FROM users
		WHERE github_id IS NOT NULL AND lower(github_login) = lower($1) ORDER BY created_at LIMIT 1`
	return scanUser(s.pool.QueryRow(ctx, q, login))
}

func (s *PostgresStore) SetUserTOTP(ctx context.Context, userID string, secret []byte, enabled bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE users SET totp_secret = $2, totp_enabled = $3 WHERE id = $1`, userID, secret, enabled)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) UseTOTPStep(ctx context.Context, userID string, step int64) (bool, error) {
	// One statement, so two logins with the same code cannot both pass.
	tag, err := s.pool.Exec(ctx, `UPDATE users SET totp_last_step = $2 WHERE id = $1 AND totp_last_step < $2`, userID, step)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
