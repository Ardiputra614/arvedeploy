package build

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/runtimever"
)

type hintsRunner struct {
	*fakeRunner
	hints     string
	hintsSpec Spec
}

func (h *hintsRunner) Hints(_ context.Context, _ string, spec Spec) (string, error) {
	h.hintsSpec = spec
	return h.hints, nil
}

func staticOutput(workspace string, _ Spec) error {
	if err := os.MkdirAll(filepath.Join(workspace, "dist"), 0o750); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(workspace, "dist", "index.html"), []byte("ok"), 0o640)
}

func TestBuildPassesChosenVersions(t *testing.T) {
	fr := &hintsRunner{fakeRunner: &fakeRunner{onBuild: staticOutput}, hints: "package_json=1\nnode_file=18.19.0\nnode_engines=\n"}
	eng, _, _ := newTestEngine(t, fr)
	eng.Versions = &runtimever.Resolver{}
	proj := &models.Project{ID: "p1", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic}
	res, err := eng.Build(context.Background(), proj, testSHA)
	if err != nil {
		t.Fatalf("build failed: %v", err)
	}
	if fr.buildSpec.NodeVersion != "18.19.0" || fr.buildSpec.GoVersion != "" || fr.buildSpec.PHPVersion != "" {
		t.Fatalf("unexpected spec %+v", fr.buildSpec)
	}
	if fr.hintsSpec.OutputDir != "dist" {
		t.Fatalf("hints got %+v", fr.hintsSpec)
	}
	if !strings.Contains(res.Log, "arvedeploy: Node.js 18.19.0 (from .nvmrc 18.19.0)") {
		t.Fatalf("log does not say which Node.js was used:\n%s", res.Log)
	}
}

func TestBuildWithoutVersionsUsesPins(t *testing.T) {
	fr := &hintsRunner{fakeRunner: &fakeRunner{onBuild: staticOutput}, hints: "node_file=18.19.0\n"}
	eng, _, _ := newTestEngine(t, fr)
	proj := &models.Project{ID: "p1", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetReactStatic}
	if _, err := eng.Build(context.Background(), proj, testSHA); err != nil {
		t.Fatalf("build failed: %v", err)
	}
	if fr.buildSpec.NodeVersion != "" {
		t.Fatalf("an engine without a resolver must use the pins: %+v", fr.buildSpec)
	}
}

func TestBuildRejectsBadVersionSetting(t *testing.T) {
	fr := &hintsRunner{fakeRunner: &fakeRunner{onBuild: staticOutput}}
	eng, _, _ := newTestEngine(t, fr)
	eng.Versions = &runtimever.Resolver{}
	proj := &models.Project{ID: "p1", RepoFullName: "acme/web", Branch: "main", Preset: models.PresetGoBinary, GoVersion: "latest"}
	if _, err := eng.Build(context.Background(), proj, testSHA); err == nil || !strings.Contains(err.Error(), "runtime versions") {
		t.Fatalf("expected a version error, got %v", err)
	}
	if fr.buildSpec.Preset != "" {
		t.Fatal("the build must not run")
	}
}

func TestSettingsFingerprintVersions(t *testing.T) {
	p := &models.Project{Preset: models.PresetNextJSNode}
	before := SettingsFingerprint(p)
	p.NodeVersion = "18"
	if SettingsFingerprint(p) == before {
		t.Fatal("a version setting must change the fingerprint")
	}
	p.NodeVersion = ""
	if SettingsFingerprint(p) != before {
		t.Fatal("no version settings must keep the old fingerprint")
	}
}

func TestSystemRunnerVersionArgs(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf '%s|' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &SystemRunner{HelperBin: helper}
	out, err := r.Build(context.Background(), "/ws", Spec{Preset: models.PresetLaravel, NodeVersion: "18.20.4", PHPVersion: "1.4.0"})
	if err != nil {
		t.Fatal(err)
	}
	if out != "run|/ws|laravel|||node=18.20.4|php=1.4.0|" {
		t.Fatalf("args %q", out)
	}
	out, _ = r.Build(context.Background(), "/ws", Spec{Preset: models.PresetGoBinary, BuildTarget: "."})
	if out != "run|/ws|go-binary||.|" {
		t.Fatalf("args %q", out)
	}
	out, _ = r.Hints(context.Background(), "/ws", Spec{Preset: models.PresetGoBinary, BuildTarget: "."})
	if out != "hints|/ws|go-binary||.|" {
		t.Fatalf("args %q", out)
	}
}
