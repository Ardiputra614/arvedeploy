package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/admission"
	"github.com/arvedeploy/arvedeploy/internal/artifact"
	"github.com/arvedeploy/arvedeploy/internal/build"
	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

type HealthChecker interface {
	Check(ctx context.Context, project *models.Project, release *models.Release) error
}

type TrafficSwitcher interface {
	Switch(ctx context.Context, project *models.Project, candidate *models.Release) error
	Revert(ctx context.Context, project *models.Project, previous *models.Release) error
	Clear(ctx context.Context, project *models.Project) error
}

// SourceBuilder checks out and builds a repository commit into staged artifact
// form. It is implemented by build.Engine and replaced with a fake in tests.
type SourceBuilder interface {
	ResolveCommit(ctx context.Context, project *models.Project) (string, error)
	Build(ctx context.Context, project *models.Project, commitSHA string) (*build.Result, error)
}

type Worker struct {
	ID        string
	Store     store.Store
	Admission *admission.Controller
	Runtime   *runtime.Manager
	Health    HealthChecker
	Switcher  TrafficSwitcher
	Builder   SourceBuilder
	// EnsureToolchain installs the Node.js or PHP an app built on GitHub runs
	// with ("" is the pinned version); a build on this server installs it
	// itself. Nil skips it.
	EnsureToolchain func(ctx context.Context, name, version string) error
	DataDir         string
	MasterKey       []byte
	Logger          *slog.Logger
	// DrainTimeout keeps the previous native process running after traffic
	// moved to the new release so requests already proxied to it can finish.
	DrainTimeout time.Duration
	// Sleep is replaceable in tests.
	Sleep func(ctx context.Context, d time.Duration)
	// CancelPollInterval is how often a running deployment checks whether a
	// user asked to stop it. Zero means two seconds.
	CancelPollInterval time.Duration
	// Certs issues HTTPS certificates for new domains after a successful
	// deployment when AutoTLS is true (ARVEDEPLOY_SSL_MODE=auto).
	Certs CertIssuer
	// CertRoot is where certbot keeps live certificates (default
	// /etc/letsencrypt/live); used to check the service user can see them.
	CertRoot string
	AutoTLS  bool

	busy sync.Map // project ID -> *sync.Mutex, see lockProject
}

func (w *Worker) sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	if w.Sleep != nil {
		w.Sleep(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// ProcessOnce acquires at most one pending job (global apply concurrency = 1) and executes the release pipeline.
func (w *Worker) ProcessOnce(ctx context.Context) (bool, error) {
	job, err := w.Store.AcquireNextJob(ctx, w.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	// Record how the job ended even when the worker is shutting down, so a
	// restart never leaves it "running" and blocking the project's queue.
	jobCtx := context.WithoutCancel(ctx)

	dep, err := w.Store.GetDeployment(ctx, job.DeploymentID)
	if err != nil {
		_ = w.Store.CompleteJob(jobCtx, job.ID, "failed")
		return true, err
	}
	proj, err := w.Store.GetProject(ctx, job.ProjectID)
	if err != nil {
		_ = w.Store.CompleteJob(jobCtx, job.ID, "failed")
		return true, err
	}
	if isTerminal(dep.Status) {
		_ = w.Store.CompleteJob(jobCtx, job.ID, "completed")
		return true, nil
	}
	if requested, _ := w.Store.DeploymentCancelRequested(ctx, dep.ID); requested {
		// Stopped while waiting to run again, for example after a lease expired.
		w.markCancelled(jobCtx, proj, dep)
		_ = w.Store.CompleteJob(jobCtx, job.ID, "completed")
		return true, nil
	}

	runCtx, cancelRun := context.WithCancelCause(ctx)
	defer cancelRun(nil)
	stopWatch := w.watchCancel(runCtx, dep.ID, cancelRun)
	defer w.lockProject(proj.ID)()
	err = w.executePipeline(runCtx, proj, dep, stopWatch)
	stopWatch()
	if errors.Is(err, errCancelledByUser) {
		_ = w.Store.CompleteJob(jobCtx, job.ID, "completed")
		return true, nil
	}
	if err != nil {
		_ = w.Store.CompleteJob(jobCtx, job.ID, "failed")
		return true, err
	}
	_ = w.Store.CompleteJob(jobCtx, job.ID, "completed")
	return true, nil
}

// executePipeline runs one deployment. stopCancelWatch ends the user's chance
// to stop it and reports whether they did; it is called before the traffic
// switch, which must not be interrupted halfway.
func (w *Worker) executePipeline(ctx context.Context, proj *models.Project, dep *models.Deployment, stopCancelWatch func() bool) error {
	// Status and log writes use a context that outlives a stop request or a
	// worker shutdown, so the deployment never stays half-way in the UI.
	wctx := context.WithoutCancel(ctx)
	logStep := func(level, msg string) {
		_ = w.Store.AppendDeploymentLog(wctx, &models.DeploymentLog{
			DeploymentID: dep.ID,
			Level:        level,
			Message:      msg,
			CreatedAt:    time.Now().UTC(),
		})
	}
	setPhase := func(phase string) {
		dep.Phase = phase
		_ = w.Store.SetDeploymentPhase(wctx, dep.ID, phase)
	}
	failDeployment := func(reason string, cause error) error {
		if errors.Is(context.Cause(ctx), errCancelledByUser) {
			w.markCancelled(wctx, proj, dep)
			return errCancelledByUser
		}
		if ctx.Err() != nil {
			reason = workerStoppedReason + " (" + reason + ")"
		}
		now := time.Now().UTC()
		dep.Status = models.StatusFailed
		dep.ErrorMessage = fmt.Sprintf("%s: %v", reason, cause)
		dep.FinishedAt = &now
		_ = w.Store.UpdateDeployment(wctx, dep)
		logStep("error", dep.ErrorMessage)
		_ = w.Store.AddNotification(wctx, &models.Notification{
			ID:        fmt.Sprintf("notif-%d", now.UnixNano()),
			ProjectID: proj.ID,
			Severity:  "critical",
			Title:     fmt.Sprintf("Deployment failed for %s", proj.Name),
			Message:   dep.ErrorMessage,
			CreatedAt: now,
		})
		return cause
	}

	// 1. Validating & Admission Control
	dep.Status = models.StatusValidating
	_ = w.Store.UpdateDeployment(ctx, dep)
	setPhase(models.PhasePrepare)
	logStep("info", "Running resource admission check")

	if err := w.Admission.CheckDeployment(w.DataDir, proj.Preset); err != nil {
		return failDeployment("admission check rejected", err)
	}

	// 2. Preparing candidate release
	dep.Status = models.StatusStarting
	_ = w.Store.UpdateDeployment(ctx, dep)
	logStep("info", "Preparing candidate release slot")

	// Only presets with implemented start/health/switch/rollback are allowed.
	if !proj.Preset.Supported() {
		return failDeployment("runtime preset is not supported by the deployment worker yet", fmt.Errorf("%s requires runtime start/switch support", proj.Preset))
	}
	onGitHub := proj.BuildMode == models.BuildModeGitHub
	if dep.CommitSHA == "" || dep.CommitSHA == "manual-trigger" {
		if onGitHub {
			return failDeployment("project ini di-build di GitHub", errors.New("jalankan workflow ARVEDEPLOY di tab Actions repository"))
		}
		if proj.RepoFullName == "" || w.Builder == nil {
			return failDeployment("deployment has no commit/artifact to materialize", errors.New("missing commit sha"))
		}
		logStep("info", fmt.Sprintf("Resolving %s branch %s", proj.RepoFullName, proj.Branch))
		sha, err := w.Builder.ResolveCommit(ctx, proj)
		if err != nil {
			return failDeployment("resolve repository branch head", err)
		}
		dep.CommitSHA = sha
		if err := w.Store.UpdateDeployment(ctx, dep); err != nil {
			return failDeployment("persist resolved commit", err)
		}
		logStep("info", "Resolved commit "+sha)
	}
	if err := build.ValidateCommitSHA(dep.CommitSHA); err != nil {
		return failDeployment("invalid deployment commit", err)
	}

	// Read the staged artifact manifest (if present) before materialization so
	// the declared entrypoint and preset survive into the release metadata.
	staged, stagedErr := w.readStagedManifest(proj.ID, dep.CommitSHA)
	if stagedErr == nil && proj.RepoFullName != "" && !w.stagedMatchesSettings(proj, dep.CommitSHA, staged) {
		// A build left from an earlier attempt at this commit (a failed
		// deployment keeps its staging) was made with other build settings,
		// such as another Go package or frontend folder. Build again.
		logStep("info", "Build settings changed since this commit was last built; it must be built again")
		stagedErr = errStagedSettingsChanged
	}
	if onGitHub && stagedErr != nil {
		return failDeployment("hasil build GitHub untuk commit ini tidak bisa dipakai; jalankan lagi workflow ARVEDEPLOY di GitHub", stagedErr)
	}
	needsSource := !onGitHub && proj.RepoFullName != "" && (stagedErr != nil || dep.TriggerType == "github_webhook")
	if needsSource {
		if w.Builder == nil {
			return failDeployment("source builds are disabled", errors.New("build runner is not configured"))
		}
		logStep("info", fmt.Sprintf("Building source %s at %s", proj.RepoFullName, dep.CommitSHA))
		result, err := w.Builder.Build(build.WithPhaseReporter(ctx, setPhase), proj, dep.CommitSHA)
		if err != nil {
			if result != nil {
				w.logBuildOutput(ctx, dep.ID, result.Log, logStep)
			}
			return failDeployment("source build failed", err)
		}
		w.logBuildOutput(ctx, dep.ID, result.Log, logStep)
		staged = result.Manifest
		stagedErr = nil
		if dep.ArtifactDigest == "" && result.Manifest != nil {
			dep.ArtifactDigest = result.Manifest.SHA256
			_ = w.Store.UpdateDeployment(ctx, dep)
		}
		logStep("info", "Source build completed and staged as an immutable artifact")
	}
	if stagedErr == nil && staged.Preset != proj.Preset {
		return failDeployment("artifact preset mismatch", fmt.Errorf("artifact preset %s does not match project preset %s", staged.Preset, proj.Preset))
	}
	entrypoint := ""
	if stagedErr == nil {
		entrypoint = staged.Entrypoint
		if staged.RuntimeTool != "" && w.EnsureToolchain != nil {
			logStep("info", strings.TrimSpace(fmt.Sprintf("Checking runtime toolchain %s %s", staged.RuntimeTool, staged.RuntimeVersion)))
			if err := w.EnsureToolchain(ctx, staged.RuntimeTool, staged.RuntimeVersion); err != nil {
				return failDeployment("install runtime toolchain", err)
			}
		}
	}

	setPhase(models.PhaseStart)
	releaseID := fmt.Sprintf("rel-%s-%d", proj.ID, time.Now().UTC().UnixNano())
	releaseDir, err := w.Runtime.MaterializeRelease(proj.ID, dep.CommitSHA, releaseID)
	if err != nil {
		return failDeployment("materialize staged artifact", err)
	}
	logStep("info", "Staged artifact materialized into immutable release directory")

	prevActive, _ := w.Store.GetActiveRelease(ctx, proj.ID)
	candidate := &models.Release{
		ID:           releaseID,
		ProjectID:    proj.ID,
		ArtifactPath: releaseDir,
		ManifestJSON: releaseManifestJSON(dep.CommitSHA, proj.Preset, entrypoint),
		HealthStatus: "unknown",
		IsActive:     false,
		CreatedAt:    time.Now().UTC(),
	}

	startedCandidate := false
	succeeded := false
	defer func() {
		if startedCandidate && !succeeded {
			if err := w.Runtime.StopReleaseProcess(proj.ID, candidate.ID); err != nil {
				logStep("warn", "Failed to stop candidate process during cleanup: "+err.Error())
			}
		}
	}()

	if proj.Preset.IsNative() {
		if entrypoint == "" {
			entrypoint, err = runtime.DetectEntrypoint(releaseDir)
			if err != nil {
				return failDeployment("detect entrypoint", err)
			}
			candidate.ManifestJSON = releaseManifestJSON(dep.CommitSHA, proj.Preset, entrypoint)
		}
		env, err := w.runtimeEnv(ctx, proj.ID)
		if err != nil {
			return failDeployment("load runtime environment", err)
		}
		port, err := w.Runtime.AllocatePort(30000, 39999)
		if err != nil {
			return failDeployment("allocate port", err)
		}
		state, err := w.Runtime.StartProcess(ctx, proj.ID, releaseID, releaseDir, entrypoint, env, port)
		if err != nil {
			return failDeployment("start process", err)
		}
		startedCandidate = true
		candidate.Port = state.Port
		logStep("info", fmt.Sprintf("Started candidate process on port %d", state.Port))
	}

	if err := w.Store.CreateRelease(ctx, candidate); err != nil {
		return failDeployment("create candidate release", err)
	}
	dep.ReleaseID = candidate.ID
	_ = w.Store.UpdateDeployment(ctx, dep)

	// 3. Health check before traffic switch
	dep.Status = models.StatusHealthCheck
	_ = w.Store.UpdateDeployment(ctx, dep)
	setPhase(models.PhaseHealthCheck)
	logStep("info", "Running candidate health check")

	if err := w.Health.Check(ctx, proj, candidate); err != nil {
		if w.Runtime != nil && proj.Preset.IsNative() {
			if lines := w.Runtime.TailLog(proj.ID, candidate.ID, 25); len(lines) > 0 {
				logStep("error", "Application output (last lines):")
				for _, l := range lines {
					logStep("error", "  "+l)
				}
			} else {
				logStep("error", "The application wrote nothing to its log; check that it listens on the PORT variable (or an env var set to 127.0.0.1:${PORT}).")
			}
		}
		candidate.HealthStatus = "unhealthy"
		_ = w.Store.UpdateRelease(ctx, candidate)
		return failDeployment("candidate health check failed; active release preserved", err)
	}
	candidate.HealthStatus = "healthy"
	if err := w.Store.UpdateRelease(ctx, candidate); err != nil {
		return failDeployment("persist candidate health status", err)
	}

	// Last point where a stop request is honoured: from here on the traffic
	// switch and its rollback must run to the end.
	if stopCancelWatch != nil && stopCancelWatch() {
		w.markCancelled(wctx, proj, dep)
		return errCancelledByUser
	}

	// 4. Atomic traffic switch. Hold the project's traffic lock until the
	// active release is recorded, and re-read the active release under it: a
	// rollback may have changed it while this build was running.
	unlockTraffic, err := w.Store.LockProjectTraffic(ctx, proj.ID)
	if err != nil {
		return failDeployment("lock project traffic", err)
	}
	defer unlockTraffic()
	if current, err := w.Store.GetActiveRelease(ctx, proj.ID); err == nil {
		prevActive = current
	} else if errors.Is(err, store.ErrNotFound) {
		prevActive = nil
	} else {
		return failDeployment("reload active release", err)
	}
	dep.Status = models.StatusSwitching
	_ = w.Store.UpdateDeployment(ctx, dep)
	setPhase(models.PhaseSwitch)
	logStep("info", "Switching traffic to candidate release")

	if err := w.Switcher.Switch(ctx, proj, candidate); err != nil {
		w.revertOrClear(ctx, proj, prevActive, logStep)
		return failDeployment("traffic switch failed; reverted to previous release", err)
	}

	// 5. Verifying active release
	dep.Status = models.StatusVerifying
	_ = w.Store.UpdateDeployment(ctx, dep)
	setPhase(models.PhaseVerify)
	logStep("info", "Verifying live endpoint")

	if err := w.Health.Check(ctx, proj, candidate); err != nil {
		w.revertOrClear(ctx, proj, prevActive, logStep)
		return failDeployment("post-switch verification failed; rolled back to previous release", err)
	}

	if err := w.Store.SetActiveRelease(ctx, proj.ID, candidate.ID); err != nil {
		w.revertOrClear(ctx, proj, prevActive, logStep)
		return failDeployment("activate release metadata", err)
	}
	unlockTraffic()
	succeeded = true

	now := time.Now().UTC()
	dep.Status = models.StatusSuccess
	dep.FinishedAt = &now
	_ = w.Store.UpdateDeployment(ctx, dep)
	proj.Status = "active"
	proj.UpdatedAt = now
	_ = w.Store.UpdateProject(ctx, proj)

	// Stop the previous native process only after the new release is live and
	// the drain window passed: nginx reloads gracefully, so its old workers may
	// still be finishing requests proxied to the previous port.
	if proj.Preset.IsNative() && prevActive != nil && prevActive.ID != candidate.ID {
		if w.DrainTimeout > 0 {
			logStep("info", fmt.Sprintf("Draining previous release for %s before stopping it", w.DrainTimeout))
			w.sleep(ctx, w.DrainTimeout)
		}
		if err := w.Runtime.StopReleaseProcess(proj.ID, prevActive.ID); err != nil {
			logStep("warn", "Release is active but stopping the previous process failed: "+err.Error())
		}
	}

	// Retention: keep the active release, the previous release (for rollback),
	// and the newest N releases configured on the project.
	protected := map[string]bool{candidate.ID: true}
	if prevActive != nil {
		protected[prevActive.ID] = true
	}
	if removed, err := w.Runtime.PruneReleases(proj.ID, protected, proj.RetentionCount); err != nil {
		logStep("warn", "Release activated but retention cleanup failed: "+err.Error())
	} else if len(removed) > 0 {
		logStep("info", fmt.Sprintf("Retention cleanup removed %d old release(s)", len(removed)))
	}

	if err := w.Runtime.CleanupStaging(proj.ID, dep.CommitSHA); err != nil {
		logStep("warn", "Release activated but staging cleanup failed: "+err.Error())
	}
	w.issuePendingCertificates(ctx, proj, candidate, logStep)
	logStep("info", "Deployment succeeded and traffic verified")
	return nil
}

// revertOrClear restores traffic to the previous release, or removes traffic
// when this was the project's first release and there is nothing to fall back
// to. It never leaves nginx or the static `current` symlink pointing at a
// release that failed verification or activation.
func (w *Worker) revertOrClear(ctx context.Context, proj *models.Project, prevActive *models.Release, logStep func(level, msg string)) {
	if prevActive != nil {
		if err := w.Switcher.Revert(ctx, proj, prevActive); err != nil {
			logStep("warn", "Failed to revert traffic to previous release: "+err.Error())
		}
		if err := w.Store.SetActiveRelease(ctx, proj.ID, prevActive.ID); err != nil {
			logStep("warn", "Failed to restore previous active release metadata: "+err.Error())
		}
		return
	}
	if err := w.Switcher.Clear(ctx, proj); err != nil {
		logStep("warn", "Failed to clear traffic for a failed first release: "+err.Error())
	}
}

// readStagedManifest loads the manifest stored alongside the uploaded artifact.
var errStagedSettingsChanged = errors.New("staged artifact was built with other build settings")

// stagedMatchesSettings reports whether a staged artifact can be deployed for
// a project that builds from source: it was built with the project's current
// build settings, or it was uploaded through the API.
func (w *Worker) stagedMatchesSettings(proj *models.Project, commitSHA string, staged *artifact.Manifest) bool {
	if staged.BuildSettings != "" {
		return staged.BuildSettings == build.SettingsFingerprint(proj)
	}
	_, err := os.Stat(filepath.Join(w.Runtime.ReleasesDir, proj.ID, "staging", commitSHA, artifact.UploadedMarker))
	return err == nil
}

func (w *Worker) readStagedManifest(projectID, commitSHA string) (*artifact.Manifest, error) {
	path := filepath.Join(w.Runtime.ReleasesDir, projectID, "staging", commitSHA, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return artifact.ParseAndValidateManifest(data, projectID)
}

// logBuildOutput writes a bounded, line-oriented build log to the deployment
// log. Build output never contains credentials: the checkout token is removed
// before the build command runs.
func (w *Worker) logBuildOutput(ctx context.Context, deploymentID, output string, logStep func(level, msg string)) {
	output = strings.TrimSpace(output)
	if output == "" {
		return
	}
	const maxBytes = 16 * 1024
	if len(output) > maxBytes {
		output = "... build log truncated ...\n" + output[len(output)-maxBytes:]
	}
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		logStep("info", line)
	}
}

// runtimeEnv decrypts runtime-scope environment variables for a project.
// Values are never logged.
func (w *Worker) runtimeEnv(ctx context.Context, projectID string) ([]string, error) {
	vars, err := w.Store.ListEnvVars(ctx, projectID)
	if err != nil {
		return nil, err
	}
	sort.Slice(vars, func(i, j int) bool { return vars[i].Key < vars[j].Key })
	out := make([]string, 0, len(vars))
	for _, ev := range vars {
		if ev.Scope != "runtime" {
			continue
		}
		if len(w.MasterKey) != 32 {
			return nil, errors.New("master key is required to decrypt runtime environment variables")
		}
		plain, err := crypto.DecryptAESGCM(w.MasterKey, ev.Ciphertext)
		if err != nil {
			return nil, fmt.Errorf("decrypt env var %s: %w", ev.Key, err)
		}
		out = append(out, ev.Key+"="+string(plain))
	}
	return out, nil
}

func releaseManifestJSON(commitSHA string, preset models.RuntimePreset, entrypoint string) string {
	b, err := json.Marshal(map[string]string{
		"commit_sha": commitSHA,
		"preset":     string(preset),
		"entrypoint": entrypoint,
	})
	if err != nil {
		return "{}"
	}
	return string(b)
}
