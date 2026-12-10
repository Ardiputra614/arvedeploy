package build

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/artifact"
	"github.com/arvedeploy/arvedeploy/internal/models"
)

const testSHA = "0123456789012345678901234567890123456789"

type fakeRunner struct {
	resolveSHA   string
	resolveErr   error
	checkoutErr  error
	buildErr     error
	cleanupCalls int
	tokenSeen    string
	tokenContent string
	buildSpec    Spec
	onBuild      func(workspace string, spec Spec) error
	onCheckout   func(workspace string) error
}

func (f *fakeRunner) Resolve(_ context.Context, _, _, tokenFile string) (string, error) {
	f.tokenSeen = tokenFile
	return f.resolveSHA, f.resolveErr
}

func (f *fakeRunner) Checkout(_ context.Context, workspace, _, _ string, tokenFile string) (string, error) {
	f.tokenSeen = tokenFile
	if tokenFile != "-" {
		data, err := os.ReadFile(tokenFile)
		if err != nil {
			return "", err
		}
		f.tokenContent = string(data)
	}
	if f.onCheckout != nil {
		if err := f.onCheckout(workspace); err != nil {
			return "", err
		}
	}
	return "checkout log", f.checkoutErr
}

func (f *fakeRunner) Build(_ context.Context, workspace string, spec Spec) (string, error) {
	f.buildSpec = spec
	if f.onBuild != nil {
		if err := f.onBuild(workspace, spec); err != nil {
			return "build log", err
		}
	}
	return "build log", f.buildErr
}

func (f *fakeRunner) Cleanup(_ context.Context, workspace string) error {
	f.cleanupCalls++
	return os.RemoveAll(workspace)
}

func newTestEngine(t *testing.T, runner Runner) (*Engine, string, string) {
	t.Helper()
	builds := t.TempDir()
	releases := t.TempDir()
	return &Engine{
		BuildsDir:       builds,
		ReleasesDir:     releases,
		Runner:          runner,
		Timeout:         10 * time.Second,
		MaxArchiveBytes: 10 << 20,
	}, builds, releases
}

func TestStaticSourceBuildStagesValidatedArtifact(t *testing.T) {
	fr := &fakeRunner{}
	fr.onBuild = func(workspace string, spec Spec) error {
		if spec.Preset != models.PresetReactStatic || spec.OutputDir != "dist" {
			return errors.New("unexpected build spec")
		}
		dir := filepath.Join(workspace, "dist", "assets")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(workspace, "dist", "index.html"), []byte("<html>ok</html>"), 0o640); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "app.js"), []byte("console.log(1)"), 0o640)
	}
	eng, builds, releases := newTestEngine(t, fr)
	proj := &models.Project{ID: "p1", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic}

	res, err := eng.Build(context.Background(), proj, testSHA)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	if res.Manifest.ProjectID != "p1" || res.Manifest.CommitSHA != testSHA || res.Manifest.Preset != models.PresetReactStatic {
		t.Fatalf("unexpected manifest: %+v", res.Manifest)
	}
	if res.Manifest.Entrypoint != "" {
		t.Fatalf("static manifest must not declare an entrypoint, got %q", res.Manifest.Entrypoint)
	}
	unpacked := filepath.Join(res.StagingDir, "unpacked")
	if data, err := os.ReadFile(filepath.Join(unpacked, "index.html")); err != nil || string(data) != "<html>ok</html>" {
		t.Fatalf("unpacked index missing: %v %q", err, data)
	}
	if err := artifact.VerifyFileSHA256(filepath.Join(res.StagingDir, "artifact.tar.gz"), res.Manifest.SHA256); err != nil {
		t.Fatalf("manifest digest does not match archive: %v", err)
	}
	manifestData, err := os.ReadFile(filepath.Join(res.StagingDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := artifact.ParseAndValidateManifest(manifestData, "p1"); err != nil {
		t.Fatalf("staged manifest invalid: %v", err)
	}
	if _, err := os.Stat(filepath.Join(builds, "p1", testSHA)); !os.IsNotExist(err) {
		t.Fatalf("build workspace was not cleaned up: %v", err)
	}
	if fr.cleanupCalls != 1 {
		t.Fatalf("expected one cleanup call, got %d", fr.cleanupCalls)
	}
	if _, err := os.Stat(filepath.Join(releases, "p1", "staging", testSHA)); err != nil {
		t.Fatalf("staging not created: %v", err)
	}
}

func TestGoSourceBuildStagesExecutable(t *testing.T) {
	fr := &fakeRunner{}
	fr.onBuild = func(workspace string, spec Spec) error {
		if spec.Preset != models.PresetGoBinary || spec.BuildTarget != "./cmd/app" {
			return errors.New("unexpected build spec")
		}
		if err := os.MkdirAll(filepath.Join(workspace, "out"), 0o750); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(workspace, "out", "app"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	}
	eng, _, _ := newTestEngine(t, fr)
	proj := &models.Project{
		ID: "p1", RepoFullName: "acme/api", Branch: "main", Preset: models.PresetGoBinary,
		BuildTarget: "./cmd/app",
	}
	res, err := eng.Build(context.Background(), proj, testSHA)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	if res.Manifest.Entrypoint != "app" {
		t.Fatalf("expected app entrypoint, got %q", res.Manifest.Entrypoint)
	}
	info, err := os.Stat(filepath.Join(res.StagingDir, "unpacked", "app"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("staged binary is not executable: %v", info.Mode())
	}
}

func TestGoSourceBuildRejectsSymlinkedBinary(t *testing.T) {
	fr := &fakeRunner{onBuild: func(workspace string, _ Spec) error {
		out := filepath.Join(workspace, "out")
		if err := os.MkdirAll(out, 0o750); err != nil {
			return err
		}
		target := filepath.Join(out, "real")
		if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			return err
		}
		return os.Symlink(target, filepath.Join(out, "app"))
	}}
	eng, _, _ := newTestEngine(t, fr)
	proj := &models.Project{ID: "p1", RepoFullName: "acme/api", Branch: "main", Preset: models.PresetGoBinary}
	if _, err := eng.Build(context.Background(), proj, testSHA); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlinked Go output to be rejected, got %v", err)
	}
}

func TestSourceBuildRejectsMissingIndex(t *testing.T) {
	fr := &fakeRunner{onBuild: func(workspace string, _ Spec) error {
		return os.MkdirAll(filepath.Join(workspace, "dist"), 0o750)
	}}
	eng, _, _ := newTestEngine(t, fr)
	proj := &models.Project{ID: "p1", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic}
	if _, err := eng.Build(context.Background(), proj, testSHA); err == nil || !strings.Contains(err.Error(), "index.html") {
		t.Fatalf("expected missing index.html error, got %v", err)
	}
}

func TestSourceBuildRejectsSymlinkedOutput(t *testing.T) {
	fr := &fakeRunner{onBuild: func(workspace string, _ Spec) error {
		dir := filepath.Join(workspace, "dist")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("ok"), 0o640); err != nil {
			return err
		}
		return os.Symlink("/etc/passwd", filepath.Join(dir, "leak"))
	}}
	eng, _, _ := newTestEngine(t, fr)
	proj := &models.Project{ID: "p1", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic}
	if _, err := eng.Build(context.Background(), proj, testSHA); err == nil {
		t.Fatal("expected symlink output to be rejected")
	}
}

func TestResolveCommitUsesTokenAndNormalizesSHA(t *testing.T) {
	fr := &fakeRunner{resolveSHA: strings.ToUpper(testSHA) + "\n"}
	eng, builds, _ := newTestEngine(t, fr)
	eng.TokenProvider = func(context.Context, *models.Project) (string, error) { return strings.Repeat("t", 40), nil }
	proj := &models.Project{ID: "p1", RepoFullName: "acme/private", Branch: "release/v1"}

	sha, err := eng.ResolveCommit(context.Background(), proj)
	if err != nil {
		t.Fatalf("resolve failed: %v", err)
	}
	if sha != testSHA {
		t.Fatalf("expected normalized sha %s, got %s", testSHA, sha)
	}
	if fr.tokenSeen == "-" {
		t.Fatal("expected a token file to be passed")
	}
	if _, err := os.Stat(fr.tokenSeen); !os.IsNotExist(err) {
		t.Fatalf("token file was not removed: %v", err)
	}
	// The token file must stay under BuildsDir.
	if !strings.HasPrefix(fr.tokenSeen, builds+string(os.PathSeparator)) {
		t.Fatalf("token file escaped build root: %s", fr.tokenSeen)
	}
}

func TestBuildWithoutTokenPassesDash(t *testing.T) {
	fr := &fakeRunner{onBuild: func(workspace string, _ Spec) error {
		if err := os.MkdirAll(filepath.Join(workspace, "out"), 0o750); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(workspace, "out", "app"), []byte("x"), 0o755)
	}}
	eng, _, _ := newTestEngine(t, fr)
	proj := &models.Project{ID: "p1", RepoFullName: "acme/api", Branch: "main", Preset: models.PresetGoBinary}
	if _, err := eng.Build(context.Background(), proj, testSHA); err != nil {
		t.Fatal(err)
	}
	if fr.tokenSeen != "-" {
		t.Fatalf("expected no token, got %q", fr.tokenSeen)
	}
}

func TestBuildRejectsTraversalOutputDir(t *testing.T) {
	fr := &fakeRunner{}
	eng, _, _ := newTestEngine(t, fr)
	proj := &models.Project{ID: "p1", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic, OutputDir: "../secret"}
	if _, err := eng.Build(context.Background(), proj, testSHA); err == nil {
		t.Fatal("expected traversal output_dir to be rejected")
	}
}

func TestBuildRejectsCheckoutAndBuildErrors(t *testing.T) {
	eng, _, _ := newTestEngine(t, &fakeRunner{checkoutErr: errors.New("auth failed")})
	proj := &models.Project{ID: "p1", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic}
	if _, err := eng.Build(context.Background(), proj, testSHA); err == nil || !strings.Contains(err.Error(), "checkout") {
		t.Fatalf("expected checkout error, got %v", err)
	}

	eng, _, _ = newTestEngine(t, &fakeRunner{buildErr: errors.New("npm failed")})
	res, err := eng.Build(context.Background(), proj, testSHA)
	if err == nil || !strings.Contains(err.Error(), "build") {
		t.Fatalf("expected build error, got %v", err)
	}
	if res == nil || !strings.Contains(res.Log, "build log") {
		t.Fatalf("expected partial build log on failure, got %+v", res)
	}
}

func TestValidateHelpers(t *testing.T) {
	for _, branch := range []string{"main", "release/v1.2", "feature_a-b"} {
		if err := ValidateBranch(branch); err != nil {
			t.Fatalf("branch %q should be valid: %v", branch, err)
		}
	}
	for _, branch := range []string{"-evil", "../main", "main/", "a..b", "a/.hidden", ""} {
		if err := ValidateBranch(branch); err == nil {
			t.Fatalf("branch %q should be rejected", branch)
		}
	}
	if _, err := NormalizeOutputDir(models.PresetReactStatic, ""); err != nil {
		t.Fatal(err)
	}
	if out, _ := NormalizeOutputDir(models.PresetReactStatic, ""); out != "dist" {
		t.Fatalf("expected dist default, got %q", out)
	}
	if target, _ := NormalizeBuildTarget(models.PresetGoBinary, "cmd/api"); target != "./cmd/api" {
		t.Fatalf("unexpected target %q", target)
	}
	if target, _ := NormalizeBuildTarget(models.PresetGoBinary, ""); target != "." {
		t.Fatalf("unexpected default target %q", target)
	}
}

func TestGoSourceBuildShipsFrontendAsPublic(t *testing.T) {
	fr := &fakeRunner{}
	fr.onBuild = func(workspace string, spec Spec) error {
		if spec.OutputDir != "frontend/dist" || spec.BuildTarget != "./backend/cmd/server" {
			return errors.New("unexpected build spec")
		}
		if err := os.MkdirAll(filepath.Join(workspace, "out"), 0o750); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(workspace, "frontend", "dist", "assets"), 0o750); err != nil {
			return err
		}
		_ = os.WriteFile(filepath.Join(workspace, "frontend", "dist", "index.html"), []byte("<html>ui</html>"), 0o644)
		_ = os.WriteFile(filepath.Join(workspace, "frontend", "dist", "assets", "a.js"), []byte("js"), 0o644)
		return os.WriteFile(filepath.Join(workspace, "out", "app"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	}
	eng, _, _ := newTestEngine(t, fr)
	proj := &models.Project{
		ID: "p1", RepoFullName: "acme/leadgen", Branch: "main", Preset: models.PresetGoBinary,
		BuildTarget: "./backend/cmd/server", OutputDir: "frontend/dist",
	}
	res, err := eng.Build(context.Background(), proj, testSHA)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	unpacked := filepath.Join(res.StagingDir, "unpacked")
	if b, err := os.ReadFile(filepath.Join(unpacked, "public", "index.html")); err != nil || string(b) != "<html>ui</html>" {
		t.Fatalf("frontend not shipped: %v", err)
	}
	if _, err := os.Stat(filepath.Join(unpacked, "public", "assets", "a.js")); err != nil {
		t.Fatal("frontend assets missing")
	}
	if _, err := os.Stat(filepath.Join(unpacked, "app")); err != nil {
		t.Fatal("binary missing")
	}
	for _, bad := range []string{"dist", "../x/dist", "/abs/dist"} {
		if _, err := NormalizeOutputDir(models.PresetGoBinary, bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
