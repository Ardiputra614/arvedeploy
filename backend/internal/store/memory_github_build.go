package store

import (
	"context"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func (m *MemoryStore) SetProjectBuildMode(_ context.Context, id, mode string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return ErrNotFound
	}
	p.BuildMode = mode
	m.projects[id] = p
	return nil
}

func waitingForGitHub(d models.Deployment) bool {
	return d.Status == models.StatusQueued && d.Phase == models.PhaseGitHubBuild
}

func (m *MemoryStore) ClaimWaitingBuild(_ context.Context, id, digest string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deployments[id]
	if !ok || !waitingForGitHub(d) {
		return false, nil
	}
	d.Phase = models.PhasePrepare
	d.ArtifactDigest = digest
	m.deployments[id] = d
	return true, nil
}

func (m *MemoryStore) EndWaitingBuild(_ context.Context, id string, status models.DeploymentStatus, message string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deployments[id]
	if !ok || !waitingForGitHub(d) {
		return false, nil
	}
	now := time.Now().UTC()
	d.Status, d.ErrorMessage, d.FinishedAt = status, message, &now
	m.deployments[id] = d
	return true, nil
}

func (m *MemoryStore) ExpireWaitingBuilds(_ context.Context, before time.Time, message string) ([]models.Deployment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	var out []models.Deployment
	for id, d := range m.deployments {
		if !waitingForGitHub(d) || !d.StartedAt.Before(before) {
			continue
		}
		d.Status, d.ErrorMessage, d.FinishedAt = models.StatusFailed, message, &now
		m.deployments[id] = d
		out = append(out, d)
	}
	return out, nil
}
