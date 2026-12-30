package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

var (
	ErrNotFound      = errors.New("record not found")
	ErrDuplicate     = errors.New("duplicate record")
	ErrProjectLocked = errors.New("project already has an active deployment job")
	// ErrNotCancellable is returned when stopping a deployment that already
	// finished.
	ErrNotCancellable = errors.New("deployment already finished")
)

type Store interface {
	// Users & RBAC
	GetUserByEmail(ctx context.Context, email string) (*models.User, error)
	GetUserByID(ctx context.Context, id string) (*models.User, error)
	GetUserByGitHubID(ctx context.Context, githubID int64) (*models.User, error)
	// GetUserByGitHubLogin finds the account last seen with a GitHub username.
	GetUserByGitHubLogin(ctx context.Context, login string) (*models.User, error)
	CreateUser(ctx context.Context, u *models.User) error
	// SetUserTOTP stores the encrypted authenticator secret (nil removes it).
	SetUserTOTP(ctx context.Context, userID string, secret []byte, enabled bool) error
	// UseTOTPStep records that a code of this time step was used. It returns
	// false when the same or a later step was already used.
	UseTOTPStep(ctx context.Context, userID string, step int64) (bool, error)
	CountUsers(ctx context.Context) (int, error)
	ListMemberships(ctx context.Context, userID string) ([]models.Membership, error)
	AddMembership(ctx context.Context, m *models.Membership) error

	// Sessions (server-side, restart-safe)
	CreateSession(ctx context.Context, s *models.Session) error
	GetSession(ctx context.Context, tokenHash string) (*models.Session, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	DeleteExpiredSessions(ctx context.Context, before time.Time) error

	// Projects
	ListProjects(ctx context.Context) ([]models.Project, error)
	GetProject(ctx context.Context, id string) (*models.Project, error)
	FindProjectByRepoBranch(ctx context.Context, repoFullName, branch string) (*models.Project, error)
	// ListProjectsByRepoBranch returns every deployable (not archived/paused)
	// project tracking repo+branch, so one push can deploy several projects.
	ListProjectsByRepoBranch(ctx context.Context, repoFullName, branch string) ([]models.Project, error)
	CreateProject(ctx context.Context, p *models.Project) error
	UpdateProject(ctx context.Context, p *models.Project) error
	// SetProjectMaintenance turns the maintenance page on or off.
	SetProjectMaintenance(ctx context.Context, id string, on bool) error
	// SetProjectAutoDeploy turns deploy-on-push on or off.
	SetProjectAutoDeploy(ctx context.Context, id string, on bool) error
	// SetProjectBuildMode sets where the project is built.
	SetProjectBuildMode(ctx context.Context, id, mode string) error

	// GitHub connection (token encrypted with the control-plane master key)
	SaveGitHubConnection(ctx context.Context, c *models.GitHubConnection) error
	GetGitHubConnection(ctx context.Context) (*models.GitHubConnection, error)
	DeleteGitHubConnection(ctx context.Context) error

	// GitHub App installations
	SaveGitHubInstallation(ctx context.Context, inst *models.GitHubInstallation) error
	GetGitHubInstallation(ctx context.Context, id int64) (*models.GitHubInstallation, error)
	ListGitHubInstallations(ctx context.Context) ([]models.GitHubInstallation, error)
	DeleteGitHubInstallation(ctx context.Context, id int64) error

	// Single-use auth flow state (OAuth state, device codes, install state)
	CreateAuthFlow(ctx context.Context, f *models.AuthFlow) error
	GetAuthFlow(ctx context.Context, idHash, kind string) (*models.AuthFlow, error)
	// ConsumeAuthFlow atomically deletes and returns an unexpired flow.
	ConsumeAuthFlow(ctx context.Context, idHash, kind string) (*models.AuthFlow, error)
	DeleteExpiredAuthFlows(ctx context.Context, before time.Time) error

	// Domains
	ListDomains(ctx context.Context, projectID string) ([]models.Domain, error)
	CreateDomain(ctx context.Context, d *models.Domain) error
	UpdateDomain(ctx context.Context, d *models.Domain) error
	DeleteDomain(ctx context.Context, projectID, domainID string) error
	// DeleteProject removes a project with its domains, deployments, logs,
	// releases, environment variables and jobs, plus project-scoped
	// memberships. Audit logs are kept. ErrNotFound when it does not exist.
	DeleteProject(ctx context.Context, projectID string) error

	// Deployments, Releases & Logs
	CreateDeployment(ctx context.Context, d *models.Deployment) error
	GetDeployment(ctx context.Context, id string) (*models.Deployment, error)
	GetDeploymentByDeliveryID(ctx context.Context, projectID, deliveryID string) (*models.Deployment, error)
	ListDeployments(ctx context.Context, projectID string) ([]models.Deployment, error)
	UpdateDeployment(ctx context.Context, d *models.Deployment) error
	// SetDeploymentPhase records the step a running deployment is on.
	SetDeploymentPhase(ctx context.Context, id, phase string) error
	// A deployment waiting for GitHub Actions is QUEUED on PhaseGitHubBuild.
	// ClaimWaitingBuild ends the wait when the build arrived and
	// EndWaitingBuild when it will not. Both are atomic and return false when
	// the deployment is no longer waiting (stopped, superseded, timed out).
	ClaimWaitingBuild(ctx context.Context, id, digest string) (bool, error)
	EndWaitingBuild(ctx context.Context, id string, status models.DeploymentStatus, message string) (bool, error)
	// ExpireWaitingBuilds fails the builds that have been waited for since
	// before the given time and returns them.
	ExpireWaitingBuilds(ctx context.Context, before time.Time, message string) ([]models.Deployment, error)
	// LatestDeployments returns the newest deployment of every project.
	LatestDeployments(ctx context.Context) ([]models.Deployment, error)
	AppendDeploymentLog(ctx context.Context, log *models.DeploymentLog) error
	ListDeploymentLogs(ctx context.Context, deploymentID string, afterSeq int64) ([]models.DeploymentLog, error)

	CreateRelease(ctx context.Context, r *models.Release) error
	UpdateRelease(ctx context.Context, r *models.Release) error
	GetRelease(ctx context.Context, id string) (*models.Release, error)
	GetActiveRelease(ctx context.Context, projectID string) (*models.Release, error)
	SetActiveRelease(ctx context.Context, projectID, releaseID string) error
	// LockProjectTraffic serialises changes to a project's live traffic and
	// active release across the API and worker processes (deploy switch,
	// rollback, restart after reboot, domain/TLS re-apply). The returned
	// function releases the lock and is safe to call more than once.
	LockProjectTraffic(ctx context.Context, projectID string) (func(), error)
	ListReleases(ctx context.Context, projectID string) ([]models.Release, error)

	// Env Vars (encrypted at rest)
	ListEnvVars(ctx context.Context, projectID string) ([]models.EnvVar, error)
	UpsertEnvVar(ctx context.Context, ev *models.EnvVar) error
	DeleteEnvVar(ctx context.Context, projectID, key, scope string) error

	// Jobs (durable queue)
	EnqueueJob(ctx context.Context, j *models.Job) error
	// CountPendingJobs returns the pending jobs of one project and of all
	// projects, used to bound the build queue.
	CountPendingJobs(ctx context.Context, projectID string) (project int, total int, err error)
	// SupersedeQueuedDeployments marks the project's still-queued deployments
	// (other than keepDeploymentID) as SUPERSEDED and cancels their pending
	// jobs, so a burst of pushes builds only the newest commit.
	SupersedeQueuedDeployments(ctx context.Context, projectID, keepDeploymentID string) (int, error)
	AcquireNextJob(ctx context.Context, workerID string) (*models.Job, error)
	CompleteJob(ctx context.Context, jobID, status string) error
	// CancelDeployment stops a deployment on a user's request. A queued
	// deployment is cancelled at once (CancelDone); one the worker is
	// running gets a cancel request that the worker acts on (CancelRequested).
	// A finished deployment returns ErrNotCancellable.
	CancelDeployment(ctx context.Context, deploymentID string) (CancelResult, error)
	// DeploymentCancelRequested reports whether a user asked to stop the
	// deployment while it was running.
	DeploymentCancelRequested(ctx context.Context, deploymentID string) (bool, error)
	// RecoverOrphanedJobs ends the jobs a worker still holds as running when it
	// starts again: the process that ran them was stopped mid-deployment (for
	// example by an ARVEDEPLOY update), so nothing will finish them and their
	// lease would block the project's queue for up to 30 minutes. Their
	// deployments become CANCELLED when a stop was requested, otherwise FAILED.
	// It returns the IDs of the deployments it ended.
	RecoverOrphanedJobs(ctx context.Context, workerID, reason string) ([]string, error)

	// Server settings changed from the dashboard (key/value). GetSetting
	// returns ErrNotFound when the key was never set.
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value, updatedBy string) error

	// Audit, Monitoring, Notifications
	RecordAudit(ctx context.Context, a *models.AuditLog) error
	ListAuditLogs(ctx context.Context, limit int) ([]models.AuditLog, error)
	AddNotification(ctx context.Context, n *models.Notification) error
	ListNotifications(ctx context.Context, limit int) ([]models.Notification, error)
	RecordMonitoringSample(ctx context.Context, s *models.MonitoringSample) error
	ListMonitoringSamples(ctx context.Context, projectID string, limit int) ([]models.MonitoringSample, error)
}

// CancelResult says what CancelDeployment did.
type CancelResult string

const (
	// CancelDone means no worker was running the deployment, so it is
	// CANCELLED now and its queued job will not run.
	CancelDone CancelResult = "cancelled"
	// CancelRequested means the worker is running the deployment and will
	// stop it shortly.
	CancelRequested CancelResult = "stopping"
)

// CancelledByUserMessage is the error message of a deployment a user stopped.
const CancelledByUserMessage = "stopped by user"

// SettingACMEEmail is the Let's Encrypt contact email saved from the
// dashboard. ARVEDEPLOY_ACME_EMAIL in the env file wins over it.
const SettingACMEEmail = "acme_email"

// ACMEEmail returns the Let's Encrypt contact email: envValue when set,
// otherwise the one saved from the dashboard, otherwise "". source is "env",
// "dashboard" or "".
func ACMEEmail(ctx context.Context, st Store, envValue string) (email, source string, err error) {
	if v := strings.TrimSpace(envValue); v != "" {
		return v, "env", nil
	}
	v, err := st.GetSetting(ctx, SettingACMEEmail)
	if errors.Is(err, ErrNotFound) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if v = strings.TrimSpace(v); v == "" {
		return "", "", nil
	}
	return v, "dashboard", nil
}
