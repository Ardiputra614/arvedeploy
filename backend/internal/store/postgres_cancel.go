package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// terminalDeploymentStatuses are the statuses a deployment never leaves.
const terminalDeploymentStatuses = `('SUCCESS', 'FAILED', 'CANCELLED', 'ROLLED_BACK', 'SUPERSEDED')`

func (s *PostgresStore) CancelDeployment(ctx context.Context, deploymentID string) (CancelResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM deployments WHERE id = $1 FOR UPDATE`, deploymentID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	switch status {
	case "SUCCESS", "FAILED", "CANCELLED", "ROLLED_BACK", "SUPERSEDED":
		return "", ErrNotCancellable
	}

	// Lock the deployment's jobs first: a worker acquiring the job at the same
	// moment either already holds it (it is running) or skips it.
	rows, err := tx.Query(ctx, `SELECT status FROM jobs WHERE deployment_id = $1 FOR UPDATE`, deploymentID)
	if err != nil {
		return "", err
	}
	running := false
	for rows.Next() {
		var js string
		if err := rows.Scan(&js); err != nil {
			rows.Close()
			return "", err
		}
		if js == "running" {
			running = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}

	if running {
		// The worker stops the build or candidate process and marks the
		// deployment CANCELLED itself.
		if _, err := tx.Exec(ctx, `UPDATE deployments SET cancel_requested_at = COALESCE(cancel_requested_at, NOW()) WHERE id = $1`, deploymentID); err != nil {
			return "", err
		}
		if err := tx.Commit(ctx); err != nil {
			return "", err
		}
		return CancelRequested, nil
	}

	if _, err := tx.Exec(ctx, `UPDATE jobs SET status = 'completed', lease_owner = '', lease_expires_at = NULL, updated_at = NOW()
		WHERE deployment_id = $1 AND status = 'pending'`, deploymentID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE deployments SET status = 'CANCELLED', error_message = $2,
		cancel_requested_at = COALESCE(cancel_requested_at, NOW()), finished_at = NOW() WHERE id = $1`,
		deploymentID, CancelledByUserMessage); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return CancelDone, nil
}

func (s *PostgresStore) DeploymentCancelRequested(ctx context.Context, deploymentID string) (bool, error) {
	var requested bool
	err := s.pool.QueryRow(ctx, `SELECT cancel_requested_at IS NOT NULL FROM deployments WHERE id = $1`, deploymentID).Scan(&requested)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	return requested, err
}

func (s *PostgresStore) RecoverOrphanedJobs(ctx context.Context, workerID, reason string) ([]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `UPDATE jobs SET status = 'failed', lease_owner = '', lease_expires_at = NULL, updated_at = NOW()
		WHERE status = 'running' AND lease_owner = $1
		RETURNING deployment_id`, workerID)
	if err != nil {
		return nil, err
	}
	var jobDeps []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		jobDeps = append(jobDeps, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var ended []string
	if len(jobDeps) > 0 {
		depRows, err := tx.Query(ctx, `UPDATE deployments SET
			status = CASE WHEN cancel_requested_at IS NOT NULL THEN 'CANCELLED' ELSE 'FAILED' END,
			error_message = CASE WHEN cancel_requested_at IS NOT NULL THEN $2 ELSE $3 END,
			finished_at = NOW()
			WHERE id = ANY($1) AND status NOT IN `+terminalDeploymentStatuses+`
			RETURNING id`, jobDeps, CancelledByUserMessage, reason)
		if err != nil {
			return nil, err
		}
		for depRows.Next() {
			var id string
			if err := depRows.Scan(&id); err != nil {
				depRows.Close()
				return nil, err
			}
			ended = append(ended, id)
		}
		depRows.Close()
		if err := depRows.Err(); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return ended, nil
}
