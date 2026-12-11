package store

import "context"

// DeleteProject removes the project row; domains, deployments, logs,
// releases, env vars, secrets, notifications, samples and jobs go with it
// (ON DELETE CASCADE). Project-scoped memberships have no foreign key and are
// removed in the same transaction. Audit logs stay.
func (s *PostgresStore) DeleteProject(ctx context.Context, projectID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM memberships WHERE scope_type = 'project' AND scope_id = $1`, projectID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM projects WHERE id = $1`, projectID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}
