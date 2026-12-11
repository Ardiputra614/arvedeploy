package store

import "context"

func (m *MemoryStore) DeleteProject(_ context.Context, projectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[projectID]; !ok {
		return ErrNotFound
	}
	delete(m.projects, projectID)
	for id, d := range m.domains {
		if d.ProjectID == projectID {
			delete(m.domains, id)
		}
	}
	for id, d := range m.deployments {
		if d.ProjectID == projectID {
			delete(m.deployments, id)
			delete(m.depLogs, id)
			delete(m.cancelRequests, id)
		}
	}
	for id, r := range m.releases {
		if r.ProjectID == projectID {
			delete(m.releases, id)
		}
	}
	for id, ev := range m.envVars {
		if ev.ProjectID == projectID {
			delete(m.envVars, id)
		}
	}
	for id, j := range m.jobs {
		if j.ProjectID == projectID {
			delete(m.jobs, id)
		}
	}
	for user, list := range m.memberships {
		kept := list[:0]
		for _, ms := range list {
			if ms.ScopeType == "project" && ms.ScopeID == projectID {
				continue
			}
			kept = append(kept, ms)
		}
		m.memberships[user] = kept
	}
	return nil
}
