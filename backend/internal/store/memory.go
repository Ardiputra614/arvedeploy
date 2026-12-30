package store

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

type MemoryStore struct {
	mu            sync.RWMutex
	users         map[string]models.User
	sessions      map[string]models.Session
	memberships   map[string][]models.Membership
	projects      map[string]models.Project
	domains       map[string]models.Domain
	deployments   map[string]models.Deployment
	depLogs       map[string][]models.DeploymentLog
	releases      map[string]models.Release
	envVars       map[string]models.EnvVar
	jobs          map[string]models.Job
	auditLogs     []models.AuditLog
	notifications []models.Notification
	samples       []models.MonitoringSample
	githubConn    *models.GitHubConnection
	installations map[int64]models.GitHubInstallation
	authFlows     map[string]models.AuthFlow
	totpSteps     map[string]int64
	nextLogID     int64
	// cancelRequests holds deployments a user asked to stop while running.
	cancelRequests map[string]time.Time
	// settings holds server settings changed from the dashboard.
	settings map[string]string
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		users:       make(map[string]models.User),
		sessions:    make(map[string]models.Session),
		memberships: make(map[string][]models.Membership),
		projects:    make(map[string]models.Project),
		domains:     make(map[string]models.Domain),
		deployments: make(map[string]models.Deployment),
		depLogs:     make(map[string][]models.DeploymentLog),
		releases:    make(map[string]models.Release),
		envVars:     make(map[string]models.EnvVar),
		jobs:        make(map[string]models.Job),

		installations: make(map[int64]models.GitHubInstallation),
		authFlows:     make(map[string]models.AuthFlow),
		totpSteps:     make(map[string]int64),
	}
}

func (m *MemoryStore) GetUserByEmail(_ context.Context, email string) (*models.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if u.Email == email {
			cp := u
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) GetUserByID(_ context.Context, id string) (*models.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &u, nil
}

func (m *MemoryStore) CreateUser(_ context.Context, u *models.User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, existing := range m.users {
		if existing.Email == u.Email || (u.GitHubID != 0 && existing.GitHubID == u.GitHubID) {
			return ErrDuplicate
		}
	}
	m.users[u.ID] = *u
	return nil
}

func (m *MemoryStore) CountUsers(_ context.Context) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.users), nil
}

func (m *MemoryStore) ListMemberships(_ context.Context, userID string) ([]models.Membership, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	res := make([]models.Membership, len(m.memberships[userID]))
	copy(res, m.memberships[userID])
	return res, nil
}

func (m *MemoryStore) AddMembership(_ context.Context, mb *models.Membership) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.memberships[mb.UserID] = append(m.memberships[mb.UserID], *mb)
	return nil
}

func (m *MemoryStore) CreateSession(_ context.Context, s *models.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.sessions[s.TokenHash]; exists {
		return ErrDuplicate
	}
	m.sessions[s.TokenHash] = *s
	return nil
}

func (m *MemoryStore) GetSession(_ context.Context, tokenHash string) (*models.Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[tokenHash]
	if !ok {
		return nil, ErrNotFound
	}
	cp := s
	return &cp, nil
}

func (m *MemoryStore) DeleteSession(_ context.Context, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, tokenHash)
	return nil
}

func (m *MemoryStore) DeleteExpiredSessions(_ context.Context, before time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for tokenHash, s := range m.sessions {
		if s.ExpiresAt.Before(before) {
			delete(m.sessions, tokenHash)
		}
	}
	return nil
}

func (m *MemoryStore) ListProjects(_ context.Context) ([]models.Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]models.Project, 0, len(m.projects))
	for _, p := range m.projects {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) GetProject(_ context.Context, id string) (*models.Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.projects[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &p, nil
}

func (m *MemoryStore) FindProjectByRepoBranch(_ context.Context, repoFullName, branch string) (*models.Project, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, p := range m.projects {
		if p.RepoFullName == repoFullName && p.Branch == branch && p.Status != "archived" && p.Status != "paused" {
			cp := p
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) CreateProject(_ context.Context, p *models.Project) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ex := range m.projects {
		if ex.Slug == p.Slug {
			return ErrDuplicate
		}
	}
	p.AutoDeploy = true
	p.BuildMode = models.BuildModeServer
	m.projects[p.ID] = *p
	return nil
}

func (m *MemoryStore) UpdateProject(_ context.Context, p *models.Project) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.projects[p.ID]
	if !ok {
		return ErrNotFound
	}
	updated := *p
	updated.Maintenance = current.Maintenance
	updated.AutoDeploy = current.AutoDeploy
	updated.BuildMode = current.BuildMode
	m.projects[p.ID] = updated
	return nil
}

func (m *MemoryStore) SetProjectMaintenance(_ context.Context, id string, on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return ErrNotFound
	}
	p.Maintenance = on
	m.projects[id] = p
	return nil
}

func (m *MemoryStore) SetProjectAutoDeploy(_ context.Context, id string, on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return ErrNotFound
	}
	p.AutoDeploy = on
	m.projects[id] = p
	return nil
}

func (m *MemoryStore) SaveGitHubConnection(_ context.Context, c *models.GitHubConnection) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *c
	cp.TokenCiphertext = append([]byte(nil), c.TokenCiphertext...)
	if cp.ID == "" {
		cp.ID = "default"
	}
	if existing := m.githubConn; existing != nil {
		cp.CreatedAt = existing.CreatedAt
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	cp.UpdatedAt = time.Now().UTC()
	m.githubConn = &cp
	return nil
}

func (m *MemoryStore) GetGitHubConnection(_ context.Context) (*models.GitHubConnection, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.githubConn == nil {
		return nil, ErrNotFound
	}
	cp := *m.githubConn
	cp.TokenCiphertext = append([]byte(nil), m.githubConn.TokenCiphertext...)
	return &cp, nil
}

func (m *MemoryStore) DeleteGitHubConnection(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.githubConn = nil
	return nil
}

func (m *MemoryStore) ListDomains(_ context.Context, projectID string) ([]models.Domain, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []models.Domain
	for _, d := range m.domains {
		if projectID == "" || d.ProjectID == projectID {
			out = append(out, d)
		}
	}
	return out, nil
}

func (m *MemoryStore) CreateDomain(_ context.Context, d *models.Domain) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ex := range m.domains {
		if ex.Hostname == d.Hostname {
			return ErrDuplicate
		}
	}
	m.domains[d.ID] = *d
	return nil
}

func (m *MemoryStore) UpdateDomain(_ context.Context, d *models.Domain) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.domains[d.ID]
	if !ok || existing.ProjectID != d.ProjectID {
		return ErrNotFound
	}
	m.domains[d.ID] = *d
	return nil
}

func (m *MemoryStore) DeleteDomain(_ context.Context, projectID, domainID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.domains[domainID]
	if !ok || existing.ProjectID != projectID {
		return ErrNotFound
	}
	delete(m.domains, domainID)
	return nil
}

func (m *MemoryStore) CreateDeployment(_ context.Context, d *models.Deployment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d.DeliveryID != "" {
		for _, ex := range m.deployments {
			if ex.ProjectID == d.ProjectID && ex.DeliveryID == d.DeliveryID {
				return ErrDuplicate
			}
		}
	}
	m.deployments[d.ID] = *d
	return nil
}

func (m *MemoryStore) GetDeployment(_ context.Context, id string) (*models.Deployment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	d, ok := m.deployments[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &d, nil
}

func (m *MemoryStore) GetDeploymentByDeliveryID(_ context.Context, projectID, deliveryID string) (*models.Deployment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, d := range m.deployments {
		if d.ProjectID == projectID && d.DeliveryID == deliveryID {
			cp := d
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) ListDeployments(_ context.Context, projectID string) ([]models.Deployment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []models.Deployment
	for _, d := range m.deployments {
		if projectID == "" || d.ProjectID == projectID {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, nil
}

func (m *MemoryStore) UpdateDeployment(_ context.Context, d *models.Deployment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.deployments[d.ID]; !ok {
		return ErrNotFound
	}
	m.deployments[d.ID] = *d
	return nil
}

func (m *MemoryStore) SetDeploymentPhase(_ context.Context, id, phase string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deployments[id]
	if !ok {
		return ErrNotFound
	}
	d.Phase = phase
	m.deployments[id] = d
	return nil
}

func (m *MemoryStore) LatestDeployments(_ context.Context) ([]models.Deployment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	latest := map[string]models.Deployment{}
	for _, d := range m.deployments {
		cur, ok := latest[d.ProjectID]
		if !ok || d.StartedAt.After(cur.StartedAt) || (d.StartedAt.Equal(cur.StartedAt) && d.ID > cur.ID) {
			latest[d.ProjectID] = d
		}
	}
	out := make([]models.Deployment, 0, len(latest))
	for _, d := range latest {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProjectID < out[j].ProjectID })
	return out, nil
}

func (m *MemoryStore) AppendDeploymentLog(_ context.Context, l *models.DeploymentLog) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextLogID++
	l.ID = m.nextLogID
	if l.Seq == 0 {
		l.Seq = int64(len(m.depLogs[l.DeploymentID]) + 1)
	}
	if l.CreatedAt.IsZero() {
		l.CreatedAt = time.Now().UTC()
	}
	m.depLogs[l.DeploymentID] = append(m.depLogs[l.DeploymentID], *l)
	return nil
}

func (m *MemoryStore) ListDeploymentLogs(_ context.Context, deploymentID string, afterSeq int64) ([]models.DeploymentLog, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []models.DeploymentLog
	for _, l := range m.depLogs[deploymentID] {
		if l.Seq > afterSeq {
			out = append(out, l)
		}
	}
	return out, nil
}

func (m *MemoryStore) CreateRelease(_ context.Context, r *models.Release) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.releases[r.ID] = *r
	return nil
}

func (m *MemoryStore) UpdateRelease(_ context.Context, r *models.Release) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.releases[r.ID]; !ok {
		return ErrNotFound
	}
	m.releases[r.ID] = *r
	return nil
}

func (m *MemoryStore) GetRelease(_ context.Context, id string) (*models.Release, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.releases[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &r, nil
}

func (m *MemoryStore) GetActiveRelease(_ context.Context, projectID string) (*models.Release, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, r := range m.releases {
		if r.ProjectID == projectID && r.IsActive {
			cp := r
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) SetActiveRelease(_ context.Context, projectID, releaseID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.releases[releaseID]; !ok {
		return ErrNotFound
	}
	for id, r := range m.releases {
		if r.ProjectID == projectID {
			r.IsActive = (id == releaseID)
			m.releases[id] = r
		}
	}
	return nil
}

func (m *MemoryStore) ListReleases(_ context.Context, projectID string) ([]models.Release, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []models.Release
	for _, r := range m.releases {
		if r.ProjectID == projectID {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemoryStore) ListEnvVars(_ context.Context, projectID string) ([]models.EnvVar, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []models.EnvVar
	for _, ev := range m.envVars {
		if ev.ProjectID == projectID {
			out = append(out, ev)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (m *MemoryStore) UpsertEnvVar(_ context.Context, ev *models.EnvVar) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := ev.ProjectID + ":" + ev.Scope + ":" + ev.Key
	m.envVars[k] = *ev
	return nil
}

func (m *MemoryStore) DeleteEnvVar(_ context.Context, projectID, key, scope string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := projectID + ":" + scope + ":" + key
	if _, ok := m.envVars[k]; !ok {
		return ErrNotFound
	}
	delete(m.envVars, k)
	return nil
}

func (m *MemoryStore) EnqueueJob(_ context.Context, j *models.Job) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[j.ID] = *j
	return nil
}

func (m *MemoryStore) AcquireNextJob(_ context.Context, workerID string) (*models.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()

	// Recover jobs whose lease expired (worker crash) and terminalize jobs that
	// exhausted their attempts, mirroring the Postgres store.
	for id, j := range m.jobs {
		expired := j.Status == "running" && (j.LeaseExpires == nil || !now.Before(*j.LeaseExpires))
		if !expired && j.Status != "pending" {
			continue
		}
		if j.Attempts >= maxAttempts(j.MaxAttempts) {
			j.Status = "dead_letter"
			j.LeaseOwner = ""
			j.LeaseExpires = nil
			j.UpdatedAt = now
			m.jobs[id] = j
			m.failDeploymentForJob(j.DeploymentID, "deployment job exhausted maximum attempts", now)
			continue
		}
		if expired {
			j.Status = "pending"
			j.LeaseOwner = ""
			j.LeaseExpires = nil
			j.UpdatedAt = now
			m.jobs[id] = j
		}
	}

	runningProjects := make(map[string]bool)
	var candidates []models.Job
	for _, j := range m.jobs {
		if j.Status == "running" && j.LeaseExpires != nil && now.Before(*j.LeaseExpires) {
			runningProjects[j.ProjectID] = true
			continue
		}
		if j.Status == "pending" && j.Attempts < maxAttempts(j.MaxAttempts) {
			candidates = append(candidates, j)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].CreatedAt.Before(candidates[j].CreatedAt) })
	for _, c := range candidates {
		if runningProjects[c.ProjectID] {
			continue
		}
		lease := now.Add(30 * time.Minute)
		c.Status = "running"
		c.Attempts++
		c.LeaseOwner = workerID
		c.LeaseExpires = &lease
		c.UpdatedAt = now
		m.jobs[c.ID] = c
		cp := c
		return &cp, nil
	}
	return nil, ErrNotFound
}

func maxAttempts(configured int) int {
	if configured <= 0 {
		return 3
	}
	return configured
}

func (m *MemoryStore) failDeploymentForJob(deploymentID, reason string, now time.Time) {
	d, ok := m.deployments[deploymentID]
	if !ok {
		return
	}
	switch d.Status {
	case models.StatusSuccess, models.StatusFailed, models.StatusCancelled, models.StatusRolledBack:
		return
	}
	d.Status = models.StatusFailed
	d.ErrorMessage = reason
	d.FinishedAt = &now
	m.deployments[deploymentID] = d
}

func (m *MemoryStore) CompleteJob(_ context.Context, jobID, status string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[jobID]
	if !ok {
		return ErrNotFound
	}
	j.Status = status
	j.LeaseOwner = ""
	j.LeaseExpires = nil
	j.UpdatedAt = time.Now().UTC()
	m.jobs[jobID] = j
	return nil
}

func (m *MemoryStore) RecordAudit(_ context.Context, a *models.AuditLog) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.auditLogs = append(m.auditLogs, *a)
	return nil
}

func (m *MemoryStore) ListAuditLogs(_ context.Context, limit int) ([]models.AuditLog, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 || limit > len(m.auditLogs) {
		limit = len(m.auditLogs)
	}
	out := make([]models.AuditLog, limit)
	for i := 0; i < limit; i++ {
		out[i] = m.auditLogs[len(m.auditLogs)-1-i]
	}
	return out, nil
}

func (m *MemoryStore) AddNotification(_ context.Context, n *models.Notification) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notifications = append(m.notifications, *n)
	return nil
}

func (m *MemoryStore) ListNotifications(_ context.Context, limit int) ([]models.Notification, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 || limit > len(m.notifications) {
		limit = len(m.notifications)
	}
	out := make([]models.Notification, limit)
	for i := 0; i < limit; i++ {
		out[i] = m.notifications[len(m.notifications)-1-i]
	}
	return out, nil
}

func (m *MemoryStore) RecordMonitoringSample(_ context.Context, s *models.MonitoringSample) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.samples = append(m.samples, *s)
	return nil
}

func (m *MemoryStore) ListMonitoringSamples(_ context.Context, projectID string, limit int) ([]models.MonitoringSample, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []models.MonitoringSample
	for i := len(m.samples) - 1; i >= 0; i-- {
		if projectID == "" || m.samples[i].ProjectID == projectID {
			out = append(out, m.samples[i])
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}
