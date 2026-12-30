package models

import "time"

type RoleName string

const (
	RoleOwner     RoleName = "owner"
	RoleAdmin     RoleName = "admin"
	RoleDeveloper RoleName = "developer"
	RoleViewer    RoleName = "viewer"
)

type RuntimePreset string

const (
	PresetReactStatic     RuntimePreset = "react-static"
	PresetGoBinary        RuntimePreset = "go-binary"
	PresetGoContainer     RuntimePreset = "go-container"
	PresetNextJSNode      RuntimePreset = "nextjs-node"
	PresetGoReactEmbedded RuntimePreset = "go-react-embedded"
	PresetLaravel         RuntimePreset = "laravel"
	PresetWordPress       RuntimePreset = "wordpress"
)

// AllPresets lists every preset the database accepts (see migrations).
var AllPresets = []RuntimePreset{
	PresetReactStatic, PresetGoBinary, PresetGoContainer, PresetNextJSNode,
	PresetGoReactEmbedded, PresetLaravel, PresetWordPress,
}

func (p RuntimePreset) Valid() bool {
	switch p {
	case PresetReactStatic, PresetGoBinary, PresetGoContainer, PresetNextJSNode, PresetGoReactEmbedded, PresetLaravel, PresetWordPress:
		return true
	default:
		return false
	}
}

// Supported reports whether ARVEDEPLOY currently implements build, runtime,
// health-check, traffic switch, and rollback for this preset. Valid() only
// means the value is part of the historical schema, so new projects and
// artifacts must use Supported() to avoid accepting a preset that would fail
// much later during deployment.
func (p RuntimePreset) Supported() bool {
	switch p {
	case PresetReactStatic, PresetGoBinary, PresetNextJSNode, PresetLaravel, PresetWordPress:
		return true
	default:
		return false
	}
}

// IsNative reports whether the preset runs as a long-lived process behind
// nginx (started per release on its own port) rather than static files.
func (p RuntimePreset) IsNative() bool {
	return p == PresetGoBinary || p == PresetNextJSNode || p == PresetLaravel || p == PresetWordPress
}

type DeploymentStatus string

const (
	StatusQueued           DeploymentStatus = "QUEUED"
	StatusArtifactReceived DeploymentStatus = "ARTIFACT_RECEIVED"
	StatusValidating       DeploymentStatus = "VALIDATING"
	StatusStarting         DeploymentStatus = "STARTING"
	StatusHealthCheck      DeploymentStatus = "HEALTH_CHECK"
	StatusSwitching        DeploymentStatus = "SWITCHING"
	StatusVerifying        DeploymentStatus = "VERIFYING"
	StatusSuccess          DeploymentStatus = "SUCCESS"
	StatusFailed           DeploymentStatus = "FAILED"
	StatusCancelled        DeploymentStatus = "CANCELLED"
	StatusSuperseded       DeploymentStatus = "SUPERSEDED"
	StatusRolledBack       DeploymentStatus = "ROLLED_BACK"
)

type User struct {
	ID           string    `json:"id"`
	Email        string    `json:"email"`
	PasswordHash string    `json:"-"`
	Status       string    `json:"status"`
	GitHubID     int64     `json:"github_id,omitempty"`
	GitHubLogin  string    `json:"github_login,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	// TOTPSecret is encrypted with the master key. It may be set while
	// TOTPEnabled is still false: setup started but no code confirmed yet.
	TOTPSecret  []byte `json:"-"`
	TOTPEnabled bool   `json:"totp_enabled"`
}

type Membership struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	Role      RoleName  `json:"role"`
	ScopeType string    `json:"scope_type"` // global | project
	ScopeID   string    `json:"scope_id"`
	CreatedAt time.Time `json:"created_at"`
}

type Repository struct {
	ID            string    `json:"id"`
	Provider      string    `json:"provider"`
	Owner         string    `json:"owner"`
	Name          string    `json:"name"`
	CredentialRef string    `json:"credential_ref,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type Project struct {
	ID                string        `json:"id"`
	Name              string        `json:"name"`
	Slug              string        `json:"slug"`
	RepositoryID      string        `json:"repository_id,omitempty"`
	RepoFullName      string        `json:"repo_full_name,omitempty"`
	Branch            string        `json:"branch"`
	Preset            RuntimePreset `json:"preset"`
	Status            string        `json:"status"`
	HealthCheckPath   string        `json:"health_check_path"`
	HealthCheckStatus int           `json:"health_check_status"`
	RetentionCount    int           `json:"retention_count"`
	// OutputDir is the static build output relative to the repository root
	// (react-static only). Empty means "dist".
	OutputDir string `json:"output_dir,omitempty"`
	// BuildTarget is the Go main package path relative to the repository root
	// (go-binary only). Empty means ".".
	BuildTarget string `json:"build_target,omitempty"`
	// GoVersion, NodeVersion and PHPVersion pin a runtime version for this
	// project's builds and app. Empty means automatic: the repository's
	// go.mod, .nvmrc/.node-version or package.json engines decide, and the
	// server's pinned version is used when they ask for nothing newer. PHP is
	// the FrankenPHP release (which bundles PHP); empty is the server's.
	GoVersion   string `json:"go_version"`
	NodeVersion string `json:"node_version"`
	PHPVersion  string `json:"php_version"`
	// GitHubInstallationID is the GitHub App installation that grants access to
	// RepoFullName. Zero means the legacy manually-connected token is used.
	GitHubInstallationID int64 `json:"github_installation_id,omitempty"`
	// Maintenance makes nginx answer the project's domains with a 503
	// maintenance page. Only SetProjectMaintenance changes it, so an
	// UpdateProject with a stale copy cannot switch it off.
	Maintenance bool `json:"maintenance"`
	// AutoDeploy deploys the project on every push to Branch. New projects
	// start with it on; only SetProjectAutoDeploy changes it.
	AutoDeploy bool `json:"auto_deploy"`
	// BuildMode says where pushes are built: BuildModeServer or
	// BuildModeGitHub. Only SetProjectBuildMode changes it.
	BuildMode string `json:"build_mode"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Where a project is built.
const (
	// BuildModeServer checks out and builds the repository on this server.
	BuildModeServer = "server"
	// BuildModeGitHub waits for the project's GitHub Actions workflow to send
	// the finished build; nothing is built on this server.
	BuildModeGitHub = "github"
)

// GitHubConnection stores an encrypted GitHub token used to clone private
// repositories and list repositories/branches. The plaintext token is never
// persisted or returned by the API.
type GitHubConnection struct {
	ID              string    `json:"id"`
	Account         string    `json:"account"`
	TokenCiphertext []byte    `json:"-"`
	KeyVersion      int       `json:"key_version"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// GitHubInstallation is a GitHub App installation linked to this instance.
type GitHubInstallation struct {
	ID           int64     `json:"id"`
	AccountLogin string    `json:"account_login"`
	AccountType  string    `json:"account_type"`
	CreatedBy    string    `json:"created_by,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// AuthFlow is single-use state for GitHub web login, device login, and app
// installation. IDHash is the SHA-256 of the random id given to the browser.
type AuthFlow struct {
	IDHash    string    `json:"-"`
	Kind      string    `json:"kind"`
	UserID    string    `json:"-"`
	Payload   []byte    `json:"-"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

const (
	AuthFlowWebLogin    = "web_login"
	AuthFlowDeviceLogin = "device_login"
	AuthFlowAppInstall  = "app_install"
	AuthFlowAppManifest = "app_manifest"
)

type Domain struct {
	ID                 string     `json:"id"`
	ProjectID          string     `json:"project_id"`
	Hostname           string     `json:"hostname"`
	TLSStatus          string     `json:"tls_status"`
	VerificationStatus string     `json:"verification_status"`
	LastCheckedAt      *time.Time `json:"last_checked_at,omitempty"`
	ExpiresAt          *time.Time `json:"expires_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
}

type Release struct {
	ID           string    `json:"id"`
	ProjectID    string    `json:"project_id"`
	ArtifactPath string    `json:"artifact_path"`
	ManifestJSON string    `json:"manifest_json"`
	HealthStatus string    `json:"health_status"`
	IsActive     bool      `json:"is_active"`
	Port         int       `json:"port"`
	CreatedAt    time.Time `json:"created_at"`
}

type Deployment struct {
	ID             string           `json:"id"`
	ProjectID      string           `json:"project_id"`
	CommitSHA      string           `json:"commit_sha"`
	ArtifactDigest string           `json:"artifact_digest"`
	Status         DeploymentStatus `json:"status"`
	TriggerType    string           `json:"trigger_type"`
	DeliveryID     string           `json:"delivery_id,omitempty"`
	ReleaseID      string           `json:"release_id,omitempty"`
	ErrorMessage   string           `json:"error_message,omitempty"`
	// Phase is the step a running deployment is on (see Phase* constants);
	// it stays on the step where a deployment failed.
	Phase string `json:"phase"`
	// CommitMessage is the first line of the pushed commit's message, when
	// GitHub sent one.
	CommitMessage string     `json:"commit_message,omitempty"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
}

// Deployment phases, in the order a deployment goes through them. A
// deployment that reuses an already built artifact skips checkout and build.
const (
	// PhaseGitHubBuild is a QUEUED deployment without a job: it waits for
	// GitHub Actions to send the finished build.
	PhaseGitHubBuild = "github_build"
	PhasePrepare     = "prepare"
	PhaseCheckout    = "checkout"
	PhaseBuild       = "build"
	PhaseStart       = "start"
	PhaseHealthCheck = "health_check"
	PhaseSwitch      = "switch"
	PhaseVerify      = "verify"
)

type DeploymentLog struct {
	ID           int64     `json:"id"`
	DeploymentID string    `json:"deployment_id"`
	Seq          int64     `json:"seq"`
	Level        string    `json:"level"`
	Message      string    `json:"message"`
	CreatedAt    time.Time `json:"created_at"`
}

type AuditLog struct {
	ID           string    `json:"id"`
	ActorID      string    `json:"actor_id"`
	Action       string    `json:"action"`
	ResourceType string    `json:"resource_type"`
	ResourceID   string    `json:"resource_id"`
	MetadataJSON string    `json:"metadata_json"`
	CreatedAt    time.Time `json:"created_at"`
}

type EnvVar struct {
	ID         string    `json:"id"`
	ProjectID  string    `json:"project_id"`
	Key        string    `json:"key"`
	Scope      string    `json:"scope"` // build | runtime
	Ciphertext []byte    `json:"-"`
	KeyVersion int       `json:"key_version"`
	MaskedVal  string    `json:"masked_value"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type MonitoringSample struct {
	ID         int64     `json:"id"`
	ProjectID  string    `json:"project_id,omitempty"`
	CPUPercent float64   `json:"cpu_percent"`
	MemBytes   int64     `json:"mem_bytes"`
	DiskBytes  int64     `json:"disk_bytes"`
	RecordedAt time.Time `json:"recorded_at"`
}

type Notification struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"project_id,omitempty"`
	Severity  string     `json:"severity"` // info | warning | critical
	Title     string     `json:"title"`
	Message   string     `json:"message"`
	ReadAt    *time.Time `json:"read_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

type Job struct {
	ID           string     `json:"id"`
	ProjectID    string     `json:"project_id"`
	DeploymentID string     `json:"deployment_id"`
	Status       string     `json:"status"` // pending | running | completed | failed | dead_letter
	Attempts     int        `json:"attempts"`
	MaxAttempts  int        `json:"max_attempts"`
	LeaseOwner   string     `json:"lease_owner,omitempty"`
	LeaseExpires *time.Time `json:"lease_expires_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// Session is a server-side session record. TokenHash is the SHA-256 hash of
// the bearer token so a database leak does not expose usable session cookies.
type Session struct {
	TokenHash string    `json:"-"`
	UserID    string    `json:"user_id"`
	CSRFToken string    `json:"-"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}
