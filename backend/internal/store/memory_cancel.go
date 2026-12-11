package store

import (
	"context"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func isTerminalStatus(status models.DeploymentStatus) bool {
	switch status {
	case models.StatusSuccess, models.StatusFailed, models.StatusCancelled, models.StatusRolledBack, models.StatusSuperseded:
		return true
	}
	return false
}

func (m *MemoryStore) CancelDeployment(_ context.Context, deploymentID string) (CancelResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	dep, ok := m.deployments[deploymentID]
	if !ok {
		return "", ErrNotFound
	}
	if isTerminalStatus(dep.Status) {
		return "", ErrNotCancellable
	}
	now := time.Now().UTC()
	if m.cancelRequests == nil {
		m.cancelRequests = make(map[string]time.Time)
	}
	if _, ok := m.cancelRequests[deploymentID]; !ok {
		m.cancelRequests[deploymentID] = now
	}
	for _, j := range m.jobs {
		if j.DeploymentID == deploymentID && j.Status == "running" {
			return CancelRequested, nil
		}
	}
	for id, j := range m.jobs {
		if j.DeploymentID == deploymentID && j.Status == "pending" {
			j.Status = "completed"
			j.LeaseOwner = ""
			j.LeaseExpires = nil
			j.UpdatedAt = now
			m.jobs[id] = j
		}
	}
	dep.Status = models.StatusCancelled
	dep.ErrorMessage = CancelledByUserMessage
	dep.FinishedAt = &now
	m.deployments[deploymentID] = dep
	return CancelDone, nil
}

func (m *MemoryStore) DeploymentCancelRequested(_ context.Context, deploymentID string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.deployments[deploymentID]; !ok {
		return false, ErrNotFound
	}
	_, requested := m.cancelRequests[deploymentID]
	return requested, nil
}

func (m *MemoryStore) RecoverOrphanedJobs(_ context.Context, workerID, reason string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	var ended []string
	for id, j := range m.jobs {
		if j.Status != "running" || j.LeaseOwner != workerID {
			continue
		}
		j.Status = "failed"
		j.LeaseOwner = ""
		j.LeaseExpires = nil
		j.UpdatedAt = now
		m.jobs[id] = j
		dep, ok := m.deployments[j.DeploymentID]
		if !ok || isTerminalStatus(dep.Status) {
			continue
		}
		if _, cancelled := m.cancelRequests[dep.ID]; cancelled {
			dep.Status = models.StatusCancelled
			dep.ErrorMessage = CancelledByUserMessage
		} else {
			dep.Status = models.StatusFailed
			dep.ErrorMessage = reason
		}
		dep.FinishedAt = &now
		m.deployments[dep.ID] = dep
		ended = append(ended, dep.ID)
	}
	return ended, nil
}
