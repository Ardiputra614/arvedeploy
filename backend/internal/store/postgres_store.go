package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresStore struct {
	pool *pgxpool.Pool
	// lockPool holds connections that own project traffic locks. It is
	// separate from pool so lock holders, which still query through pool,
	// can never exhaust the connections they are waiting for.
	lockPool *pgxpool.Pool
}

func NewPostgresStore(ctx context.Context, dsn string) (*PostgresStore, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse dsn: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	lockConfig := config.Copy()
	lockConfig.MaxConns = 16
	lockConfig.MinConns = 0
	lockPool, err := pgxpool.NewWithConfig(ctx, lockConfig)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("create lock pool: %w", err)
	}
	return &PostgresStore{pool: pool, lockPool: lockPool}, nil
}

func (s *PostgresStore) Close() {
	if s.lockPool != nil {
		s.lockPool.Close()
	}
	s.pool.Close()
}

// Users & RBAC
func (s *PostgresStore) GetUserByEmail(ctx context.Context, email string) (*models.User, error) {
	const q = `SELECT id, email, password_hash, status, COALESCE(github_id, 0), github_login, created_at, totp_secret, totp_enabled FROM users WHERE email = $1`
	row := s.pool.QueryRow(ctx, q, email)
	return scanUser(row)
}

func (s *PostgresStore) GetUserByID(ctx context.Context, id string) (*models.User, error) {
	const q = `SELECT id, email, password_hash, status, COALESCE(github_id, 0), github_login, created_at, totp_secret, totp_enabled FROM users WHERE id = $1`
	row := s.pool.QueryRow(ctx, q, id)
	return scanUser(row)
}

func scanUser(row pgx.Row) (*models.User, error) {
	var u models.User
	err := row.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Status, &u.GitHubID, &u.GitHubLogin, &u.CreatedAt, &u.TOTPSecret, &u.TOTPEnabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *PostgresStore) CreateUser(ctx context.Context, u *models.User) error {
	const q = `INSERT INTO users (id, email, password_hash, status, github_id, github_login) VALUES ($1, $2, $3, $4, $5, $6)`
	var githubID any
	if u.GitHubID != 0 {
		githubID = u.GitHubID
	}
	_, err := s.pool.Exec(ctx, q, u.ID, u.Email, u.PasswordHash, u.Status, githubID, u.GitHubLogin)
	if err != nil {
		return err
	}
	return nil
}

func (s *PostgresStore) CountUsers(ctx context.Context) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *PostgresStore) ListMemberships(ctx context.Context, userID string) ([]models.Membership, error) {
	const q = `SELECT m.id, m.user_id, r.name, m.scope_type, m.scope_id, m.created_at
		FROM memberships m JOIN roles r ON r.id = m.role_id
		WHERE m.user_id = $1`
	rows, err := s.pool.Query(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Membership
	for rows.Next() {
		var m models.Membership
		if err := rows.Scan(&m.ID, &m.UserID, &m.Role, &m.ScopeType, &m.ScopeID, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) AddMembership(ctx context.Context, m *models.Membership) error {
	const q = `INSERT INTO memberships (id, user_id, role_id, scope_type, scope_id)
		VALUES ($1, $2, (SELECT id FROM roles WHERE name = $3), $4, $5)`
	_, err := s.pool.Exec(ctx, q, m.ID, m.UserID, m.Role, m.ScopeType, m.ScopeID)
	return err
}

// Sessions
func (s *PostgresStore) CreateSession(ctx context.Context, sess *models.Session) error {
	const q = `INSERT INTO sessions (token_hash, user_id, csrf_token, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5)`
	_, err := s.pool.Exec(ctx, q, sess.TokenHash, sess.UserID, sess.CSRFToken, sess.ExpiresAt, sess.CreatedAt)
	return err
}

func (s *PostgresStore) GetSession(ctx context.Context, tokenHash string) (*models.Session, error) {
	const q = `SELECT token_hash, user_id, csrf_token, expires_at, created_at FROM sessions WHERE token_hash = $1`
	var sess models.Session
	err := s.pool.QueryRow(ctx, q, tokenHash).Scan(&sess.TokenHash, &sess.UserID, &sess.CSRFToken, &sess.ExpiresAt, &sess.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

func (s *PostgresStore) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

func (s *PostgresStore) DeleteExpiredSessions(ctx context.Context, before time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at < $1`, before)
	return err
}

// GitHub connection
func (s *PostgresStore) SaveGitHubConnection(ctx context.Context, c *models.GitHubConnection) error {
	if c.ID == "" {
		c.ID = "default"
	}
	const q = `INSERT INTO github_connections (id, account, token_ciphertext, key_version, created_at, updated_at)
		VALUES ($1, $2, $3, $4, NOW(), NOW())
		ON CONFLICT (id) DO UPDATE SET account = EXCLUDED.account,
			token_ciphertext = EXCLUDED.token_ciphertext,
			key_version = EXCLUDED.key_version,
			updated_at = NOW()
		RETURNING created_at, updated_at`
	return s.pool.QueryRow(ctx, q, c.ID, c.Account, c.TokenCiphertext, c.KeyVersion).Scan(&c.CreatedAt, &c.UpdatedAt)
}

func (s *PostgresStore) GetGitHubConnection(ctx context.Context) (*models.GitHubConnection, error) {
	const q = `SELECT id, account, token_ciphertext, key_version, created_at, updated_at FROM github_connections WHERE id = 'default'`
	var c models.GitHubConnection
	err := s.pool.QueryRow(ctx, q).Scan(&c.ID, &c.Account, &c.TokenCiphertext, &c.KeyVersion, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *PostgresStore) DeleteGitHubConnection(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM github_connections WHERE id = 'default'`)
	return err
}

// Projects
func (s *PostgresStore) ListProjects(ctx context.Context) ([]models.Project, error) {
	const q = `SELECT id, name, slug, COALESCE(repository_id, ''), repo_full_name, branch, preset, status, health_check_path, health_check_status, retention_count, output_dir, build_target, go_version, node_version, php_version, github_installation_id, maintenance, auto_deploy, build_mode, created_at, updated_at FROM projects ORDER BY created_at DESC`
	rows, err := s.pool.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Project
	for rows.Next() {
		var p models.Project
		if err := rows.Scan(&p.ID, &p.Name, &p.Slug, &p.RepositoryID, &p.RepoFullName, &p.Branch, &p.Preset, &p.Status, &p.HealthCheckPath, &p.HealthCheckStatus, &p.RetentionCount, &p.OutputDir, &p.BuildTarget, &p.GoVersion, &p.NodeVersion, &p.PHPVersion, &p.GitHubInstallationID, &p.Maintenance, &p.AutoDeploy, &p.BuildMode, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PostgresStore) GetProject(ctx context.Context, id string) (*models.Project, error) {
	const q = `SELECT id, name, slug, COALESCE(repository_id, ''), repo_full_name, branch, preset, status, health_check_path, health_check_status, retention_count, output_dir, build_target, go_version, node_version, php_version, github_installation_id, maintenance, auto_deploy, build_mode, created_at, updated_at FROM projects WHERE id = $1`
	row := s.pool.QueryRow(ctx, q, id)
	return scanProject(row)
}

func (s *PostgresStore) FindProjectByRepoBranch(ctx context.Context, repoFullName, branch string) (*models.Project, error) {
	const q = `SELECT p.id, p.name, p.slug, COALESCE(p.repository_id, ''), p.repo_full_name, p.branch, p.preset, p.status, p.health_check_path, p.health_check_status, p.retention_count, p.output_dir, p.build_target, p.go_version, p.node_version, p.php_version, p.github_installation_id, p.maintenance, p.auto_deploy, p.build_mode, p.created_at, p.updated_at
		FROM projects p
		LEFT JOIN repositories r ON p.repository_id = r.id
		WHERE (p.repo_full_name = $1 OR r.owner || '/' || r.name = $1)
		  AND p.branch = $2 AND p.status NOT IN ('archived', 'paused')
		ORDER BY p.created_at
		LIMIT 1`
	row := s.pool.QueryRow(ctx, q, repoFullName, branch)
	return scanProject(row)
}

func scanProject(row pgx.Row) (*models.Project, error) {
	var p models.Project
	err := row.Scan(&p.ID, &p.Name, &p.Slug, &p.RepositoryID, &p.RepoFullName, &p.Branch, &p.Preset, &p.Status, &p.HealthCheckPath, &p.HealthCheckStatus, &p.RetentionCount, &p.OutputDir, &p.BuildTarget, &p.GoVersion, &p.NodeVersion, &p.PHPVersion, &p.GitHubInstallationID, &p.Maintenance, &p.AutoDeploy, &p.BuildMode, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *PostgresStore) CreateProject(ctx context.Context, p *models.Project) error {
	if p.RepoFullName != "" {
		if err := s.ensureRepository(ctx, p); err != nil {
			return err
		}
	}
	const q = `INSERT INTO projects (id, name, slug, repository_id, repo_full_name, branch, preset, status, health_check_path, health_check_status, retention_count, output_dir, build_target, go_version, node_version, php_version, github_installation_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`
	_, err := s.pool.Exec(ctx, q, p.ID, p.Name, p.Slug, nullIfEmpty(p.RepositoryID), p.RepoFullName, p.Branch, p.Preset, p.Status, p.HealthCheckPath, p.HealthCheckStatus, p.RetentionCount, p.OutputDir, p.BuildTarget, p.GoVersion, p.NodeVersion, p.PHPVersion, p.GitHubInstallationID)
	if isUniqueViolation(err) {
		return ErrDuplicate
	}
	if err == nil {
		// The column defaults.
		p.AutoDeploy = true
		p.BuildMode = models.BuildModeServer
	}
	return err
}

// ensureRepository creates (or reuses) the repositories row for a GitHub
// repository so webhook lookups work for projects created through the API.
func (s *PostgresStore) ensureRepository(ctx context.Context, p *models.Project) error {
	owner, name, ok := strings.Cut(p.RepoFullName, "/")
	if !ok || owner == "" || name == "" {
		return fmt.Errorf("invalid repo_full_name %q", p.RepoFullName)
	}
	sum := sha256.Sum256([]byte("github:" + p.RepoFullName))
	id := "repo_" + hex.EncodeToString(sum[:8])
	const q = `INSERT INTO repositories (id, provider, owner, name) VALUES ($1, 'github', $2, $3)
		ON CONFLICT (provider, owner, name) DO UPDATE SET provider = EXCLUDED.provider
		RETURNING id`
	if err := s.pool.QueryRow(ctx, q, id, owner, name).Scan(&p.RepositoryID); err != nil {
		return fmt.Errorf("ensure repository: %w", err)
	}
	return nil
}

func nullIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func (s *PostgresStore) UpdateProject(ctx context.Context, p *models.Project) error {
	const q = `UPDATE projects SET name=$2, slug=$3, repository_id=$4, repo_full_name=$5, branch=$6, preset=$7, status=$8, health_check_path=$9, health_check_status=$10, retention_count=$11, output_dir=$12, build_target=$13, go_version=$14, node_version=$15, php_version=$16, github_installation_id=$17, updated_at=NOW() WHERE id=$1`
	res, err := s.pool.Exec(ctx, q, p.ID, p.Name, p.Slug, nullIfEmpty(p.RepositoryID), p.RepoFullName, p.Branch, p.Preset, p.Status, p.HealthCheckPath, p.HealthCheckStatus, p.RetentionCount, p.OutputDir, p.BuildTarget, p.GoVersion, p.NodeVersion, p.PHPVersion, p.GitHubInstallationID)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) SetProjectMaintenance(ctx context.Context, id string, on bool) error {
	res, err := s.pool.Exec(ctx, `UPDATE projects SET maintenance=$2, updated_at=NOW() WHERE id=$1`, id, on)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) SetProjectAutoDeploy(ctx context.Context, id string, on bool) error {
	res, err := s.pool.Exec(ctx, `UPDATE projects SET auto_deploy=$2, updated_at=NOW() WHERE id=$1`, id, on)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Domains
func (s *PostgresStore) ListDomains(ctx context.Context, projectID string) ([]models.Domain, error) {
	const q = `SELECT id, project_id, hostname, tls_status, verification_status, last_checked_at, expires_at, created_at FROM domains WHERE project_id = $1`
	rows, err := s.pool.Query(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Domain
	for rows.Next() {
		var d models.Domain
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.Hostname, &d.TLSStatus, &d.VerificationStatus, &d.LastCheckedAt, &d.ExpiresAt, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CreateDomain(ctx context.Context, d *models.Domain) error {
	const q = `INSERT INTO domains (id, project_id, hostname, tls_status, verification_status) VALUES ($1, $2, $3, $4, $5)`
	_, err := s.pool.Exec(ctx, q, d.ID, d.ProjectID, d.Hostname, d.TLSStatus, d.VerificationStatus)
	return err
}

func (s *PostgresStore) UpdateDomain(ctx context.Context, d *models.Domain) error {
	const q = `UPDATE domains SET hostname = $2, tls_status = $3, verification_status = $4, last_checked_at = $5, expires_at = $6
		WHERE id = $1 AND project_id = $7`
	tag, err := s.pool.Exec(ctx, q, d.ID, d.Hostname, d.TLSStatus, d.VerificationStatus, d.LastCheckedAt, d.ExpiresAt, d.ProjectID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) DeleteDomain(ctx context.Context, projectID, domainID string) error {
	const q = `DELETE FROM domains WHERE id = $1 AND project_id = $2`
	tag, err := s.pool.Exec(ctx, q, domainID, projectID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Deployments, Releases & Logs
func (s *PostgresStore) CreateDeployment(ctx context.Context, d *models.Deployment) error {
	const q = `INSERT INTO deployments (id, project_id, commit_sha, artifact_digest, status, trigger_type, delivery_id, release_id, error_message, started_at, finished_at, phase, commit_message)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`
	// release_id is a nullable foreign key. An empty string is not a valid
	// release ID, so store NULL until the deployment has a release.
	_, err := s.pool.Exec(ctx, q, d.ID, d.ProjectID, d.CommitSHA, d.ArtifactDigest, d.Status, d.TriggerType, d.DeliveryID, nullIfEmpty(d.ReleaseID), d.ErrorMessage, d.StartedAt, d.FinishedAt, d.Phase, d.CommitMessage)
	return err
}

func (s *PostgresStore) GetDeployment(ctx context.Context, id string) (*models.Deployment, error) {
	const q = `SELECT id, project_id, commit_sha, artifact_digest, status, trigger_type, delivery_id, COALESCE(release_id, ''), error_message, started_at, finished_at, phase, commit_message FROM deployments WHERE id = $1`
	row := s.pool.QueryRow(ctx, q, id)
	return scanDeployment(row)
}

func (s *PostgresStore) GetDeploymentByDeliveryID(ctx context.Context, projectID, deliveryID string) (*models.Deployment, error) {
	const q = `SELECT id, project_id, commit_sha, artifact_digest, status, trigger_type, delivery_id, COALESCE(release_id, ''), error_message, started_at, finished_at, phase, commit_message FROM deployments WHERE project_id = $1 AND delivery_id = $2`
	row := s.pool.QueryRow(ctx, q, projectID, deliveryID)
	return scanDeployment(row)
}

func scanDeployment(row pgx.Row) (*models.Deployment, error) {
	var d models.Deployment
	err := row.Scan(&d.ID, &d.ProjectID, &d.CommitSHA, &d.ArtifactDigest, &d.Status, &d.TriggerType, &d.DeliveryID, &d.ReleaseID, &d.ErrorMessage, &d.StartedAt, &d.FinishedAt, &d.Phase, &d.CommitMessage)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *PostgresStore) ListDeployments(ctx context.Context, projectID string) ([]models.Deployment, error) {
	const q = `SELECT id, project_id, commit_sha, artifact_digest, status, trigger_type, delivery_id, COALESCE(release_id, ''), error_message, started_at, finished_at, phase, commit_message FROM deployments WHERE project_id = $1 ORDER BY started_at DESC`
	rows, err := s.pool.Query(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Deployment
	for rows.Next() {
		var d models.Deployment
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.CommitSHA, &d.ArtifactDigest, &d.Status, &d.TriggerType, &d.DeliveryID, &d.ReleaseID, &d.ErrorMessage, &d.StartedAt, &d.FinishedAt, &d.Phase, &d.CommitMessage); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateDeployment(ctx context.Context, d *models.Deployment) error {
	// commit_sha and artifact_digest are filled in once known: a manual deploy
	// resolves the branch head, and a source build records its digest.
	const q = `UPDATE deployments SET status=$2, release_id=$3, error_message=$4, finished_at=$5, commit_sha=$6, artifact_digest=$7 WHERE id=$1`
	res, err := s.pool.Exec(ctx, q, d.ID, d.Status, nullIfEmpty(d.ReleaseID), d.ErrorMessage, d.FinishedAt, d.CommitSHA, d.ArtifactDigest)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetDeploymentPhase records the step a running deployment is on. It touches
// nothing else, so it never undoes a cancel or a status written meanwhile.
func (s *PostgresStore) SetDeploymentPhase(ctx context.Context, id, phase string) error {
	res, err := s.pool.Exec(ctx, `UPDATE deployments SET phase = $2 WHERE id = $1`, id, phase)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// LatestDeployments returns the newest deployment of every project.
func (s *PostgresStore) LatestDeployments(ctx context.Context) ([]models.Deployment, error) {
	const q = `SELECT DISTINCT ON (project_id) id, project_id, commit_sha, artifact_digest, status, trigger_type, delivery_id, COALESCE(release_id, ''), error_message, started_at, finished_at, phase, commit_message
		FROM deployments ORDER BY project_id, started_at DESC, id DESC`
	rows, err := s.pool.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Deployment
	for rows.Next() {
		var d models.Deployment
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.CommitSHA, &d.ArtifactDigest, &d.Status, &d.TriggerType, &d.DeliveryID, &d.ReleaseID, &d.ErrorMessage, &d.StartedAt, &d.FinishedAt, &d.Phase, &d.CommitMessage); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *PostgresStore) AppendDeploymentLog(ctx context.Context, log *models.DeploymentLog) error {
	const q = `INSERT INTO deployment_logs (deployment_id, seq, level, message)
		SELECT $1, COALESCE(MAX(seq), 0) + 1, $2, $3
		FROM deployment_logs WHERE deployment_id = $1
		RETURNING seq`
	return s.pool.QueryRow(ctx, q, log.DeploymentID, log.Level, log.Message).Scan(&log.Seq)
}

func (s *PostgresStore) ListDeploymentLogs(ctx context.Context, deploymentID string, afterSeq int64) ([]models.DeploymentLog, error) {
	const q = `SELECT id, deployment_id, seq, level, message, created_at FROM deployment_logs WHERE deployment_id = $1 AND seq > $2 ORDER BY seq`
	rows, err := s.pool.Query(ctx, q, deploymentID, afterSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.DeploymentLog
	for rows.Next() {
		var l models.DeploymentLog
		if err := rows.Scan(&l.ID, &l.DeploymentID, &l.Seq, &l.Level, &l.Message, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CreateRelease(ctx context.Context, r *models.Release) error {
	manifestJSON := r.ManifestJSON
	if !json.Valid([]byte(manifestJSON)) {
		manifestJSON = "{}"
	}
	const q = `INSERT INTO releases (id, project_id, artifact_path, manifest_json, health_status, is_active, port, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`
	_, err := s.pool.Exec(ctx, q, r.ID, r.ProjectID, r.ArtifactPath, manifestJSON, r.HealthStatus, r.IsActive, r.Port, r.CreatedAt)
	return err
}

func (s *PostgresStore) UpdateRelease(ctx context.Context, r *models.Release) error {
	manifestJSON := r.ManifestJSON
	if !json.Valid([]byte(manifestJSON)) {
		manifestJSON = "{}"
	}
	const q = `UPDATE releases SET artifact_path = $2, manifest_json = $3, health_status = $4, is_active = $5, port = $6 WHERE id = $1`
	res, err := s.pool.Exec(ctx, q, r.ID, r.ArtifactPath, manifestJSON, r.HealthStatus, r.IsActive, r.Port)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) GetRelease(ctx context.Context, id string) (*models.Release, error) {
	const q = `SELECT id, project_id, artifact_path, manifest_json, health_status, is_active, port, created_at FROM releases WHERE id = $1`
	row := s.pool.QueryRow(ctx, q, id)
	return scanRelease(row)
}

func (s *PostgresStore) GetActiveRelease(ctx context.Context, projectID string) (*models.Release, error) {
	const q = `SELECT id, project_id, artifact_path, manifest_json, health_status, is_active, port, created_at FROM releases WHERE project_id = $1 AND is_active = TRUE`
	row := s.pool.QueryRow(ctx, q, projectID)
	return scanRelease(row)
}

func scanRelease(row pgx.Row) (*models.Release, error) {
	var r models.Release
	var manifestJSON string
	err := row.Scan(&r.ID, &r.ProjectID, &r.ArtifactPath, &manifestJSON, &r.HealthStatus, &r.IsActive, &r.Port, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.ManifestJSON = manifestJSON
	return &r, nil
}

func (s *PostgresStore) SetActiveRelease(ctx context.Context, projectID, releaseID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `UPDATE releases SET is_active = FALSE WHERE project_id = $1`, projectID); err != nil {
		return err
	}
	res, err := tx.Exec(ctx, `UPDATE releases SET is_active = TRUE WHERE id = $1 AND project_id = $2`, releaseID, projectID)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) ListReleases(ctx context.Context, projectID string) ([]models.Release, error) {
	const q = `SELECT id, project_id, artifact_path, manifest_json, health_status, is_active, port, created_at FROM releases WHERE project_id = $1 ORDER BY created_at DESC`
	rows, err := s.pool.Query(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Release
	for rows.Next() {
		r, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// Env Vars
func (s *PostgresStore) ListEnvVars(ctx context.Context, projectID string) ([]models.EnvVar, error) {
	const q = `SELECT id, project_id, key, scope, ciphertext, key_version, updated_at FROM env_vars WHERE project_id = $1`
	rows, err := s.pool.Query(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.EnvVar
	for rows.Next() {
		var ev models.EnvVar
		if err := rows.Scan(&ev.ID, &ev.ProjectID, &ev.Key, &ev.Scope, &ev.Ciphertext, &ev.KeyVersion, &ev.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpsertEnvVar(ctx context.Context, ev *models.EnvVar) error {
	const q = `INSERT INTO env_vars (id, project_id, key, scope, ciphertext, key_version)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (project_id, key, scope) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, key_version = EXCLUDED.key_version, updated_at = NOW()`
	_, err := s.pool.Exec(ctx, q, ev.ID, ev.ProjectID, ev.Key, ev.Scope, ev.Ciphertext, ev.KeyVersion)
	return err
}

func (s *PostgresStore) DeleteEnvVar(ctx context.Context, projectID, key, scope string) error {
	const q = `DELETE FROM env_vars WHERE project_id = $1 AND key = $2 AND scope = $3`
	res, err := s.pool.Exec(ctx, q, projectID, key, scope)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Jobs
func (s *PostgresStore) EnqueueJob(ctx context.Context, j *models.Job) error {
	const q = `INSERT INTO jobs (id, project_id, deployment_id, status, attempts, max_attempts, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`
	_, err := s.pool.Exec(ctx, q, j.ID, j.ProjectID, j.DeploymentID, j.Status, j.Attempts, j.MaxAttempts, j.CreatedAt, j.UpdatedAt)
	return err
}

func (s *PostgresStore) AcquireNextJob(ctx context.Context, workerID string) (*models.Job, error) {
	// Recover jobs whose lease expired (worker crash, kill -9, host reboot).
	// Without this a deployment stays "running" forever. Done in a transaction
	// so the recovery update is visible to the candidate selection below and can
	// never violate the partial unique index on (project_id) WHERE running.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	const expireQ = `
		WITH expired AS (
			UPDATE jobs
			SET status = CASE WHEN attempts >= max_attempts THEN 'dead_letter' ELSE 'pending' END,
			    lease_owner = '', lease_expires_at = NULL, updated_at = NOW()
			WHERE status = 'running' AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW()
			RETURNING id, deployment_id, attempts, max_attempts
		)
		UPDATE deployments d
		SET status = 'FAILED',
		    error_message = 'deployment job lease expired after maximum attempts',
		    finished_at = NOW()
		FROM expired e
		WHERE e.deployment_id = d.id AND e.attempts >= e.max_attempts
	`
	if _, err := tx.Exec(ctx, expireQ); err != nil {
		return nil, err
	}

	const q = `
		UPDATE jobs
		SET status = 'running', lease_owner = $1,
		    lease_expires_at = NOW() + INTERVAL '30 minutes',
		    attempts = attempts + 1, updated_at = NOW()
		WHERE id = (
			SELECT j.id FROM jobs j
			WHERE j.status = 'pending' AND j.attempts < j.max_attempts
			  AND NOT EXISTS (
				SELECT 1 FROM jobs r
				WHERE r.project_id = j.project_id AND r.id <> j.id
				  AND r.status = 'running'
				  AND r.lease_expires_at IS NOT NULL AND r.lease_expires_at >= NOW()
			  )
			ORDER BY j.created_at
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		RETURNING id, project_id, deployment_id, status, attempts, max_attempts, lease_owner, lease_expires_at, created_at, updated_at
	`
	job, err := scanJob(tx.QueryRow(ctx, q, workerID))
	if errors.Is(err, ErrNotFound) {
		// No candidate job, but the lease-recovery update above must still be
		// committed. Returning without a commit would roll it back and leave a
		// dead-lettered deployment stuck in its previous status forever.
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return nil, commitErr
		}
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return job, nil
}

func scanJob(row pgx.Row) (*models.Job, error) {
	var j models.Job
	err := row.Scan(&j.ID, &j.ProjectID, &j.DeploymentID, &j.Status, &j.Attempts, &j.MaxAttempts, &j.LeaseOwner, &j.LeaseExpires, &j.CreatedAt, &j.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *PostgresStore) CompleteJob(ctx context.Context, jobID, status string) error {
	const q = `UPDATE jobs SET status = $1, lease_owner = '', lease_expires_at = NULL, updated_at = NOW() WHERE id = $2`
	res, err := s.pool.Exec(ctx, q, status, jobID)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Audit, Monitoring, Notifications
func (s *PostgresStore) RecordAudit(ctx context.Context, a *models.AuditLog) error {
	metadataJSON := a.MetadataJSON
	if !json.Valid([]byte(metadataJSON)) {
		metadataJSON = "{}"
	}
	const q = `INSERT INTO audit_logs (id, actor_id, action, resource_type, resource_id, metadata_json, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`
	_, err := s.pool.Exec(ctx, q, a.ID, a.ActorID, a.Action, a.ResourceType, a.ResourceID, metadataJSON, a.CreatedAt)
	return err
}

func (s *PostgresStore) ListAuditLogs(ctx context.Context, limit int) ([]models.AuditLog, error) {
	const q = `SELECT id, actor_id, action, resource_type, resource_id, metadata_json, created_at FROM audit_logs ORDER BY created_at DESC LIMIT $1`
	rows, err := s.pool.Query(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.AuditLog
	for rows.Next() {
		var a models.AuditLog
		var metadataJSON string
		if err := rows.Scan(&a.ID, &a.ActorID, &a.Action, &a.ResourceType, &a.ResourceID, &metadataJSON, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.MetadataJSON = metadataJSON
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) AddNotification(ctx context.Context, n *models.Notification) error {
	const q = `INSERT INTO notifications (id, project_id, severity, title, message, read_at, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`
	_, err := s.pool.Exec(ctx, q, n.ID, nullIfEmpty(n.ProjectID), n.Severity, n.Title, n.Message, n.ReadAt, n.CreatedAt)
	return err
}

func (s *PostgresStore) ListNotifications(ctx context.Context, limit int) ([]models.Notification, error) {
	const q = `SELECT id, COALESCE(project_id, ''), severity, title, message, read_at, created_at FROM notifications ORDER BY created_at DESC LIMIT $1`
	rows, err := s.pool.Query(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Notification
	for rows.Next() {
		var n models.Notification
		if err := rows.Scan(&n.ID, &n.ProjectID, &n.Severity, &n.Title, &n.Message, &n.ReadAt, &n.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *PostgresStore) RecordMonitoringSample(ctx context.Context, s2 *models.MonitoringSample) error {
	const q = `INSERT INTO monitoring_samples (project_id, cpu_percent, mem_bytes, disk_bytes) VALUES ($1, $2, $3, $4)`
	_, err := s.pool.Exec(ctx, q, nullIfEmpty(s2.ProjectID), s2.CPUPercent, s2.MemBytes, s2.DiskBytes)
	return err
}

func (s *PostgresStore) ListMonitoringSamples(ctx context.Context, projectID string, limit int) ([]models.MonitoringSample, error) {
	const q = `SELECT id, COALESCE(project_id, ''), cpu_percent, mem_bytes, disk_bytes, recorded_at FROM monitoring_samples WHERE project_id = $1 ORDER BY recorded_at DESC LIMIT $2`
	rows, err := s.pool.Query(ctx, q, projectID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.MonitoringSample
	for rows.Next() {
		var s2 models.MonitoringSample
		if err := rows.Scan(&s2.ID, &s2.ProjectID, &s2.CPUPercent, &s2.MemBytes, &s2.DiskBytes, &s2.RecordedAt); err != nil {
			return nil, err
		}
		out = append(out, s2)
	}
	return out, rows.Err()
}
