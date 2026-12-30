package store

import (
	"context"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func (s *PostgresStore) SetProjectBuildMode(ctx context.Context, id, mode string) error {
	res, err := s.pool.Exec(ctx, `UPDATE projects SET build_mode=$2, updated_at=NOW() WHERE id=$1`, id, mode)
	if err != nil {
		return err
	}
	if res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ClaimWaitingBuild(ctx context.Context, id, digest string) (bool, error) {
	res, err := s.pool.Exec(ctx, `UPDATE deployments SET phase = $2, artifact_digest = $3
		WHERE id = $1 AND status = 'QUEUED' AND phase = $4`, id, models.PhasePrepare, digest, models.PhaseGitHubBuild)
	if err != nil {
		return false, err
	}
	return res.RowsAffected() == 1, nil
}

func (s *PostgresStore) EndWaitingBuild(ctx context.Context, id string, status models.DeploymentStatus, message string) (bool, error) {
	res, err := s.pool.Exec(ctx, `UPDATE deployments SET status = $2, error_message = $3, finished_at = NOW()
		WHERE id = $1 AND status = 'QUEUED' AND phase = $4`, id, status, message, models.PhaseGitHubBuild)
	if err != nil {
		return false, err
	}
	return res.RowsAffected() == 1, nil
}

func (s *PostgresStore) ExpireWaitingBuilds(ctx context.Context, before time.Time, message string) ([]models.Deployment, error) {
	rows, err := s.pool.Query(ctx, `UPDATE deployments SET status = 'FAILED', error_message = $2, finished_at = NOW()
		WHERE status = 'QUEUED' AND phase = $3 AND started_at < $1
		RETURNING id, project_id, commit_sha`, before, message, models.PhaseGitHubBuild)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.Deployment
	for rows.Next() {
		d := models.Deployment{Status: models.StatusFailed, ErrorMessage: message}
		if err := rows.Scan(&d.ID, &d.ProjectID, &d.CommitSHA); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
