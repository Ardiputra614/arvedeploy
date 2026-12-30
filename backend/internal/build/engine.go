package build

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/artifact"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/runtimever"
)

const (
	// DefaultTimeout bounds a checkout plus build.
	DefaultTimeout = 20 * time.Minute
	// DefaultMaxArchiveBytes bounds the packaged release.
	DefaultMaxArchiveBytes = 256 * 1024 * 1024
	// MaxLogBytes bounds build output retained in deployment logs.
	MaxLogBytes = 64 * 1024
)

// Runner executes the privileged checkout/build operations. The production
// implementation invokes a constrained helper through sudo; tests substitute a
// fake runner.
type Runner interface {
	Resolve(ctx context.Context, repoURL, branch, tokenFile string) (string, error)
	Checkout(ctx context.Context, workspace, repoURL, sha, tokenFile string) (string, error)
	Build(ctx context.Context, workspace string, spec Spec) (string, error)
	Cleanup(ctx context.Context, workspace string) error
}

// HintsRunner is a Runner that can read version hints (go.mod, .nvmrc,
// package.json engines) from a checkout.
type HintsRunner interface {
	Hints(ctx context.Context, workspace string, spec Spec) (string, error)
}

// Spec describes a build without exposing a free-form shell command.
type Spec struct {
	Preset      models.RuntimePreset
	OutputDir   string
	BuildTarget string
	// GoVersion, NodeVersion and PHPVersion are exact versions to build and
	// run with; empty uses the server's pinned toolchain.
	GoVersion   string
	NodeVersion string
	PHPVersion  string
}

// Result is a validated, immutable artifact staged for the deployment worker.
type Result struct {
	CommitSHA  string
	StagingDir string
	Manifest   *artifact.Manifest
	Log        string
}

// Engine checks out a repository at an exact commit, builds it in a sandboxed
// runner, and stages the output using the same manifest/extraction contract as
// uploaded artifacts.
type Engine struct {
	BuildsDir   string
	ReleasesDir string
	Runner      Runner
	// TokenProvider returns a clone token for the project's repository: a
	// short-lived GitHub App installation token or the legacy stored token.
	TokenProvider   func(ctx context.Context, project *models.Project) (string, error)
	Timeout         time.Duration
	MaxArchiveBytes int64
	Logger          *slog.Logger
	// Versions chooses Go, Node.js and PHP versions per project. Nil builds
	// every project with the pinned toolchains.
	Versions *runtimever.Resolver
}

func (e *Engine) timeout() time.Duration {
	if e.Timeout > 0 {
		return e.Timeout
	}
	return DefaultTimeout
}

func (e *Engine) maxArchiveBytes() int64 {
	if e.MaxArchiveBytes > 0 {
		return e.MaxArchiveBytes
	}
	return DefaultMaxArchiveBytes
}

// ResolveCommit resolves the project branch head to a full commit SHA.
func (e *Engine) ResolveCommit(ctx context.Context, project *models.Project) (string, error) {
	if e.Runner == nil {
		return "", errors.New("build runner is not configured")
	}
	if err := ValidateRepoFullName(project.RepoFullName); err != nil {
		return "", err
	}
	if err := ValidateBranch(project.Branch); err != nil {
		return "", err
	}
	url, err := repoURL(project.RepoFullName)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, e.timeout())
	defer cancel()

	token, tokenFile, cleanup, err := e.tokenFile(ctx, project, "resolve", "")
	if err != nil {
		return "", err
	}
	defer cleanup()
	_ = token
	sha, err := e.Runner.Resolve(ctx, url, project.Branch, tokenFile)
	if err != nil {
		return "", err
	}
	sha = strings.TrimSpace(sha)
	if err := ValidateCommitSHA(sha); err != nil {
		return "", fmt.Errorf("repository returned an invalid commit: %w", err)
	}
	return strings.ToLower(sha), nil
}

// Build checks out project.RepoFullName at commitSHA, runs the fixed build for
// the project preset, and writes staging/<sha>/{artifact.tar.gz,manifest.json,
// unpacked}. It never returns a staging directory unless every step passed.
func (e *Engine) Build(ctx context.Context, project *models.Project, commitSHA string) (*Result, error) {
	if e.Runner == nil {
		return nil, errors.New("build runner is not configured")
	}
	if err := ValidateRepoFullName(project.RepoFullName); err != nil {
		return nil, err
	}
	if err := ValidateCommitSHA(commitSHA); err != nil {
		return nil, err
	}
	commitSHA = strings.ToLower(commitSHA)
	url, err := repoURL(project.RepoFullName)
	if err != nil {
		return nil, err
	}
	outputDir, err := NormalizeOutputDir(project.Preset, project.OutputDir)
	if err != nil {
		return nil, err
	}
	buildTarget, err := NormalizeBuildTarget(project.Preset, project.BuildTarget)
	if err != nil {
		return nil, err
	}
	if e.BuildsDir == "" || e.ReleasesDir == "" {
		return nil, errors.New("build directories are not configured")
	}
	if !safeSegment(project.ID) {
		return nil, errors.New("invalid project id")
	}

	workspace := filepath.Join(e.BuildsDir, project.ID, commitSHA)
	if !pathWithin(e.BuildsDir, workspace) {
		return nil, errors.New("invalid build workspace")
	}
	if _, statErr := os.Stat(workspace); statErr == nil {
		if err := e.Runner.Cleanup(ctx, workspace); err != nil {
			return nil, fmt.Errorf("clear build workspace: %w", err)
		}
	}
	if err := os.MkdirAll(workspace, 0o770); err != nil {
		return nil, fmt.Errorf("create build workspace: %w", err)
	}
	defer func() {
		if err := e.Runner.Cleanup(context.Background(), workspace); err != nil && e.Logger != nil {
			e.Logger.Warn("failed to clean build workspace", "project_id", project.ID, "error", err)
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, e.timeout())
	defer cancel()

	_, tokenFile, cleanup, err := e.tokenFile(ctx, project, "build", commitSHA)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	logBuf := newHeadTail(MaxLogBytes)
	ReportPhase(ctx, models.PhaseCheckout)
	checkoutLog, err := e.Runner.Checkout(ctx, workspace, url, commitSHA, tokenFile)
	logBuf.WriteString(checkoutLog)
	if err != nil {
		return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, fmt.Errorf("checkout %s at %s: %w", project.RepoFullName, shortSHA(commitSHA), err)
	}
	spec := Spec{
		Preset:      project.Preset,
		OutputDir:   outputDir,
		BuildTarget: buildTarget,
	}
	if e.Versions != nil {
		var hints runtimever.Hints
		if hr, ok := e.Runner.(HintsRunner); ok {
			out, err := hr.Hints(ctx, workspace, spec)
			if err != nil {
				return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, fmt.Errorf("read version hints: %w", err)
			}
			hints = runtimever.ParseHints(out)
		}
		choice, lines, err := e.Versions.Resolve(ctx, project.Preset, outputDir, runtimever.FromProject(project), hints)
		for _, line := range lines {
			logBuf.WriteString("arvedeploy: " + line + "\n")
		}
		if err != nil {
			return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, fmt.Errorf("choose runtime versions: %w", err)
		}
		spec.GoVersion, spec.NodeVersion, spec.PHPVersion = choice.Go, choice.Node, choice.PHP
	}
	ReportPhase(ctx, models.PhaseBuild)
	buildLog, err := e.Runner.Build(ctx, workspace, spec)
	logBuf.WriteString(buildLog)
	if err != nil {
		return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, fmt.Errorf("build %s: %w", project.RepoFullName, err)
	}

	stagingRoot := filepath.Join(e.ReleasesDir, project.ID, "staging", commitSHA)
	if !pathWithin(e.ReleasesDir, stagingRoot) {
		return nil, errors.New("invalid staging path")
	}
	unpacked := filepath.Join(stagingRoot, "unpacked")
	if err := os.RemoveAll(stagingRoot); err != nil {
		return nil, fmt.Errorf("clear staging directory: %w", err)
	}
	if err := os.MkdirAll(unpacked, 0o750); err != nil {
		return nil, fmt.Errorf("create staging directory: %w", err)
	}
	success := false
	defer func() {
		if !success {
			_ = os.RemoveAll(stagingRoot)
		}
	}()

	entrypoint := ""
	switch project.Preset {
	case models.PresetReactStatic:
		if err := e.stageStatic(workspace, outputDir, unpacked); err != nil {
			return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, err
		}
	case models.PresetGoBinary:
		if err := e.stageGoBinary(workspace, unpacked); err != nil {
			return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, err
		}
		if outputDir != "" {
			// The app finds its frontend at ./public (its working directory
			// is the release directory).
			public := filepath.Join(unpacked, "public")
			if err := os.MkdirAll(public, 0o750); err != nil {
				return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, err
			}
			if err := e.stageStatic(workspace, outputDir, public); err != nil {
				return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, err
			}
		}
		entrypoint = "app"
	case models.PresetNextJSNode:
		if err := e.stageNextJS(workspace, unpacked); err != nil {
			return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, err
		}
		entrypoint = "start"
	case models.PresetLaravel:
		if err := stageAssembledApp(workspace, unpacked, "Laravel", appFiles[models.PresetLaravel]); err != nil {
			return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, err
		}
		entrypoint = "start"
	case models.PresetWordPress:
		if err := stageAssembledApp(workspace, unpacked, "WordPress", appFiles[models.PresetWordPress]); err != nil {
			return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, err
		}
		entrypoint = "start"
	default:
		return nil, fmt.Errorf("preset %s cannot be built from source", project.Preset)
	}

	archivePath := filepath.Join(stagingRoot, "artifact.tar.gz")
	digest, err := artifact.PackageDirectory(unpacked, archivePath, e.maxArchiveBytes())
	if err != nil {
		return &Result{CommitSHA: commitSHA, Log: logBuf.String()}, fmt.Errorf("package build output: %w", err)
	}
	manifest := &artifact.Manifest{
		SchemaVersion: 1,
		ProjectID:     project.ID,
		CommitSHA:     commitSHA,
		Preset:        project.Preset,
		Artifact:      "artifact.tar.gz",
		SHA256:        digest,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Entrypoint:    entrypoint,
		BuildSettings: SettingsFingerprint(project),
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(stagingRoot, "manifest.json"), data, 0o640); err != nil {
		return nil, fmt.Errorf("write build manifest: %w", err)
	}
	success = true
	return &Result{
		CommitSHA:  commitSHA,
		StagingDir: stagingRoot,
		Manifest:   manifest,
		Log:        logBuf.String(),
	}, nil
}

func (e *Engine) stageStatic(workspace, outputDir, unpacked string) error {
	workspaceReal, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return fmt.Errorf("resolve build workspace: %w", err)
	}
	src := filepath.Join(workspaceReal, filepath.FromSlash(outputDir))
	srcReal, err := filepath.EvalSymlinks(src)
	if err != nil {
		return fmt.Errorf("build output directory %q not found: %w", outputDir, err)
	}
	if !pathWithin(workspaceReal, srcReal) || srcReal == workspaceReal {
		return fmt.Errorf("build output directory %q escapes the workspace", outputDir)
	}
	info, err := os.Stat(srcReal)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("build output %q is not a directory", outputDir)
	}
	index, err := os.Stat(filepath.Join(srcReal, "index.html"))
	if err != nil || !index.Mode().IsRegular() {
		return fmt.Errorf("build output %q has no index.html; check output_dir", outputDir)
	}
	if err := copyTree(srcReal, unpacked); err != nil {
		return fmt.Errorf("copy build output: %w", err)
	}
	return nil
}

func (e *Engine) stageGoBinary(workspace, unpacked string) error {
	workspaceReal, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return fmt.Errorf("resolve build workspace: %w", err)
	}
	src := filepath.Join(workspaceReal, "out", "app")
	real, err := filepath.EvalSymlinks(src)
	if err != nil {
		return fmt.Errorf("Go build did not produce out/app: %w", err)
	}
	if !pathWithin(workspaceReal, real) {
		return errors.New("Go build output escapes the workspace")
	}
	lstat, err := os.Lstat(src)
	if err != nil {
		return fmt.Errorf("Go build did not produce out/app: %w", err)
	}
	if lstat.Mode()&os.ModeSymlink != 0 {
		return errors.New("Go build output must not be a symlink")
	}
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("Go build did not produce out/app: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return errors.New("Go build output is not an executable file")
	}
	if info.Size() == 0 {
		return errors.New("Go build output is empty")
	}
	if info.Size() > artifact.MaxTotalExtractedSize {
		return errors.New("Go build output exceeds size limit")
	}
	if err := copyFile(src, filepath.Join(unpacked, "app"), 0o755); err != nil {
		return fmt.Errorf("copy Go binary: %w", err)
	}
	return nil
}

// appFiles are the regular files the build output of a preset must hold.
var appFiles = map[models.RuntimePreset][]string{
	models.PresetReactStatic: {"index.html"},
	models.PresetGoBinary:    {"app"},
	models.PresetNextJSNode:  {"server.js", "start"},
	models.PresetLaravel:     {"start", "artisan", "vendor/autoload.php", "public/index.php", ".arvedeploy-Caddyfile"},
	models.PresetWordPress:   {"start", "wp-load.php", "wp-config.php", "arvedeploy-health.php", ".arvedeploy-Caddyfile"},
}

// Entrypoint is the executable a preset's build output starts with, or ""
// for static files.
func Entrypoint(preset models.RuntimePreset) string {
	switch preset {
	case models.PresetGoBinary:
		return "app"
	case models.PresetNextJSNode, models.PresetLaravel, models.PresetWordPress:
		return "start"
	}
	return ""
}

// CheckOutput checks that an extracted build made elsewhere (GitHub Actions)
// is complete for the project's preset, like the checks a build on this
// server passes before it is staged.
func CheckOutput(project *models.Project, dir string) error {
	required, ok := appFiles[project.Preset]
	if !ok {
		return fmt.Errorf("preset %s cannot be built from source", project.Preset)
	}
	if project.Preset == models.PresetGoBinary && project.OutputDir != "" {
		required = append([]string{"public/index.html"}, required...)
	}
	for _, name := range required {
		fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
			return fmt.Errorf("build output is missing %s", name)
		}
		if name == Entrypoint(project.Preset) && fi.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("build output %s is not executable", name)
		}
	}
	return nil
}

// stageNextJS copies the assembled Next.js standalone app (out/app, built by
// the helper with server.js and the fixed "start" launcher) into staging.
func (e *Engine) stageNextJS(workspace, unpacked string) error {
	return stageAssembledApp(workspace, unpacked, "Next.js", appFiles[models.PresetNextJSNode])
}

// stageAssembledApp copies an app assembled by the build helper (out/app)
// into the release staging directory after checking that the required
// regular files exist and the launcher is executable.
func stageAssembledApp(workspace, unpacked, label string, required []string) error {
	workspaceReal, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return fmt.Errorf("resolve build workspace: %w", err)
	}
	src := filepath.Join(workspaceReal, "out", "app")
	info, err := os.Lstat(src)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%s build did not produce out/app", label)
	}
	for _, name := range required {
		fi, err := os.Lstat(filepath.Join(src, filepath.FromSlash(name)))
		if err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("%s build output is missing %s", label, name)
		}
	}
	if fi, _ := os.Stat(filepath.Join(src, "start")); fi.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s launcher is not executable", label)
	}
	if err := copyTree(src, unpacked); err != nil {
		return fmt.Errorf("copy %s app: %w", label, err)
	}
	return nil
}

func (e *Engine) tokenFile(ctx context.Context, project *models.Project, purpose, sha string) (string, string, func(), error) {
	projectID := project.ID
	cleanup := func() {}
	if e.TokenProvider == nil {
		return "", "-", cleanup, nil
	}
	token, err := e.TokenProvider(ctx, project)
	if err != nil {
		return "", "", cleanup, fmt.Errorf("load GitHub credential: %w", err)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", "-", cleanup, nil
	}
	if !validToken(token) {
		return "", "", cleanup, errors.New("stored GitHub credential has an invalid format")
	}
	name := fmt.Sprintf(".token-%s-%s", purpose, sha)
	if sha == "" {
		name = ".token-" + purpose
	}
	dir := filepath.Join(e.BuildsDir, projectID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", "", cleanup, err
	}
	path := filepath.Join(dir, name)
	if !pathWithin(e.BuildsDir, path) {
		return "", "", cleanup, errors.New("invalid token path")
	}
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		return "", "", cleanup, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = os.Remove(path)
		return "", "", cleanup, err
	}
	return token, path, func() { _ = os.Remove(path) }, nil
}

func validToken(token string) bool {
	if len(token) < 20 || len(token) > 4096 {
		return false
	}
	for _, r := range token {
		if r <= 0x20 || r >= 0x7f {
			return false
		}
	}
	return true
}

func copyTree(srcRoot, dstRoot string) error {
	files, total, err := artifact.CountTree(srcRoot)
	if err != nil {
		return err
	}
	if files == 0 {
		return errors.New("build output is empty")
	}
	if files > artifact.MaxFileCount || total > artifact.MaxTotalExtractedSize {
		return errors.New("build output exceeds artifact limits")
	}
	return filepath.WalkDir(srcRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == srcRoot {
			return nil
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstRoot, rel)
		if !pathWithin(dstRoot, target) {
			return errors.New("build output path escapes release staging")
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("build output contains symlink: %s", rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("build output contains non-regular file: %s", rel)
		}
		return copyFile(path, target, info.Mode().Perm()&0o755)
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func safeSegment(v string) bool {
	return v != "" && v != "." && v != ".." && !strings.ContainsAny(v, `/\`+"\x00")
}

func pathWithin(root, target string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	return absTarget == absRoot || strings.HasPrefix(absTarget, absRoot+string(filepath.Separator))
}

func shortSHA(v string) string {
	if len(v) > 12 {
		return v[:12]
	}
	return v
}
