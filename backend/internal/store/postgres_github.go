package store

import (
	"context"
	"errors"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (s *PostgresStore) GetUserByGitHubID(ctx context.Context, githubID int64) (*models.User, error) {
	if githubID == 0 {
		return nil, ErrNotFound
	}
	const q = `SELECT id, email, password_hash, status, COALESCE(github_id, 0), github_login, created_at, totp_secret, totp_enabled FROM users WHERE github_id = $1`
	return scanUser(s.pool.QueryRow(ctx, q, githubID))
}

func (s *PostgresStore) ListProjectsByRepoBranch(ctx context.Context, repoFullName, branch string) ([]models.Project, error) {
	const q = `SELECT p.id, p.name, p.slug, COALESCE(p.repository_id, ''), p.repo_full_name, p.branch, p.preset, p.status, p.health_check_path, p.health_check_status, p.retention_count, p.output_dir, p.build_target, p.go_version, p.node_version, p.php_version, p.github_installation_id, p.maintenance, p.auto_deploy, p.build_mode, p.created_at, p.updated_at
		FROM projects p
		LEFT JOIN repositories r ON p.repository_id = r.id
		WHERE (p.repo_full_name = $1 OR r.owner || '/' || r.name = $1)
		  AND p.branch = $2 AND p.status NOT IN ('archived', 'paused')
		ORDER BY p.created_at`
	rows, err := s.pool.Query(ctx, q, repoFullName, branch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SaveGitHubInstallation(ctx context.Context, inst *models.GitHubInstallation) error {
	const q = `INSERT INTO github_installations (id, account_login, account_type, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, NOW(), NOW())
		ON CONFLICT (id) DO UPDATE SET account_login = EXCLUDED.account_login,
			account_type = EXCLUDED.account_type,
			created_by = CASE WHEN EXCLUDED.created_by = '' THEN github_installations.created_by ELSE EXCLUDED.created_by END,
			updated_at = NOW()
		RETURNING created_by, created_at, updated_at`
	return s.pool.QueryRow(ctx, q, inst.ID, inst.AccountLogin, inst.AccountType, inst.CreatedBy).Scan(&inst.CreatedBy, &inst.CreatedAt, &inst.UpdatedAt)
}

func scanInstallation(row pgx.Row) (*models.GitHubInstallation, error) {
	var inst models.GitHubInstallation
	err := row.Scan(&inst.ID, &inst.AccountLogin, &inst.AccountType, &inst.CreatedBy, &inst.CreatedAt, &inst.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &inst, nil
}

func (s *PostgresStore) GetGitHubInstallation(ctx context.Context, id int64) (*models.GitHubInstallation, error) {
	const q = `SELECT id, account_login, account_type, created_by, created_at, updated_at FROM github_installations WHERE id = $1`
	return scanInstallation(s.pool.QueryRow(ctx, q, id))
}

func (s *PostgresStore) ListGitHubInstallations(ctx context.Context) ([]models.GitHubInstallation, error) {
	const q = `SELECT id, account_login, account_type, created_by, created_at, updated_at FROM github_installations ORDER BY id`
	rows, err := s.pool.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.GitHubInstallation{}
	for rows.Next() {
		inst, err := scanInstallation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *inst)
	}
	return out, rows.Err()
}

func (s *PostgresStore) DeleteGitHubInstallation(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM github_installations WHERE id = $1`, id)
	return err
}

func (s *PostgresStore) CreateAuthFlow(ctx context.Context, f *models.AuthFlow) error {
	if f.CreatedAt.IsZero() {
		f.CreatedAt = time.Now().UTC()
	}
	payload := f.Payload
	if payload == nil {
		payload = []byte{}
	}
	const q = `INSERT INTO auth_flows (id_hash, kind, user_id, payload, expires_at, created_at) VALUES ($1, $2, $3, $4, $5, $6)`
	_, err := s.pool.Exec(ctx, q, f.IDHash, f.Kind, f.UserID, payload, f.ExpiresAt, f.CreatedAt)
	if isUniqueViolation(err) {
		return ErrDuplicate
	}
	return err
}

func scanAuthFlow(row pgx.Row) (*models.AuthFlow, error) {
	var f models.AuthFlow
	err := row.Scan(&f.IDHash, &f.Kind, &f.UserID, &f.Payload, &f.ExpiresAt, &f.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (s *PostgresStore) GetAuthFlow(ctx context.Context, idHash, kind string) (*models.AuthFlow, error) {
	const q = `SELECT id_hash, kind, user_id, payload, expires_at, created_at FROM auth_flows
		WHERE id_hash = $1 AND kind = $2 AND expires_at > NOW()`
	return scanAuthFlow(s.pool.QueryRow(ctx, q, idHash, kind))
}

func (s *PostgresStore) ConsumeAuthFlow(ctx context.Context, idHash, kind string) (*models.AuthFlow, error) {
	const q = `DELETE FROM auth_flows WHERE id_hash = $1 AND kind = $2
		RETURNING id_hash, kind, user_id, payload, expires_at, created_at`
	f, err := scanAuthFlow(s.pool.QueryRow(ctx, q, idHash, kind))
	if err != nil {
		return nil, err
	}
	if !time.Now().UTC().Before(f.ExpiresAt) {
		return nil, ErrNotFound
	}
	return f, nil
}

func (s *PostgresStore) DeleteExpiredAuthFlows(ctx context.Context, before time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM auth_flows WHERE expires_at < $1`, before)
	return err
}

func (s *PostgresStore) CountPendingJobs(ctx context.Context, projectID string) (int, int, error) {
	var project, total int
	err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FILTER (WHERE project_id = $1), COUNT(*) FROM jobs WHERE status = 'pending'`, projectID).Scan(&project, &total)
	return project, total, err
}

func (s *PostgresStore) SupersedeQueuedDeployments(ctx context.Context, projectID, keepDeploymentID string) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Only pending jobs whose deployment has not started are superseded; a
	// running build is never interrupted.
	rows, err := tx.Query(ctx, `UPDATE jobs j SET status = 'completed', updated_at = NOW()
		FROM deployments d
		WHERE j.deployment_id = d.id AND j.project_id = $1 AND j.status = 'pending'
		  AND d.status = 'QUEUED' AND j.deployment_id <> $2
		RETURNING j.deployment_id`, projectID, keepDeploymentID)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE deployments SET status = 'SUPERSEDED', error_message = 'superseded by a newer push', finished_at = NOW()
			WHERE id = ANY($1)`, ids); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(ids), nil
}
