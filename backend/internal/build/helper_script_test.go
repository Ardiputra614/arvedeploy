package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func helperScriptPath(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test path")
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "scripts", "arvedeploy-build")
}

func writeFake(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

type fakeBuildTools struct {
	root      string
	builds    string
	bin       string
	capture   string
	git       string
	npm       string
	goBin     string
	curl      string
	php       string
	workspace string
}

func newFakeBuildTools(t *testing.T) *fakeBuildTools {
	t.Helper()
	root := t.TempDir()
	builds := filepath.Join(root, "builds")
	workspace := filepath.Join(builds, "p1", testSHA)
	if err := os.MkdirAll(workspace, 0o770); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakeBuildTools{
		root: root, builds: builds, bin: bin,
		capture:   filepath.Join(root, "capture"),
		git:       filepath.Join(bin, "git"),
		npm:       filepath.Join(bin, "npm"),
		goBin:     filepath.Join(bin, "go"),
		workspace: workspace,
	}
	writeFake(t, f.git, `#!/bin/sh
dir="$PWD"
while [ "${1:-}" = "-c" ]; do shift 2; done
if [ "$1" = "-C" ]; then dir="$2"; shift 2; fi
cmd="$1"; shift || true
case "$cmd" in
  init)
    while [ "${1:-}" = "-q" ]; do shift; done
    dir="${1:-$dir}"
    mkdir -p "$dir/.git"
    ;;
  remote) ;;
  fetch)
    while [ "${1:-}" = "--depth=1" ] || [ "${1:-}" = "--no-tags" ] || [ "${1:-}" = "origin" ]; do shift; done
    printf '%s' "${1:-}" > "$dir/.git/head"
    ;;
  checkout) ;;
  rev-parse) cat "$dir/.git/head" ;;
  ls-remote) printf '%s\t%s\n' "`+testSHA+`" "${4:-refs/heads/main}" ;;
  *) ;;
esac
if [ -n "${GIT_CONFIG_VALUE_0:-}" ]; then printf '%s' "$GIT_CONFIG_VALUE_0" > "`+f.capture+`"; fi
`)
	writeFake(t, f.npm, `#!/bin/sh
prev=""
for a in "$@"; do
  if [ "$prev" = "--prefix" ]; then cd "$a" || exit 9; fi
  prev="$a"
done
echo "npm $*" >> .npm-calls
mkdir -p dist/assets
printf '<html>built</html>' > dist/index.html
printf 'js' > dist/assets/app.js
if [ -f next.config.js ] && [ "$1" = "run" ]; then
  mkdir -p .next/standalone/node_modules/next .next/static/chunks public
  printf 'require("http")' > .next/standalone/server.js
  printf 'module.exports={}' > .next/standalone/node_modules/next/index.js
  printf 'chunk' > .next/static/chunks/main.js
  printf 'icon' > public/favicon.ico
fi
`)
	writeFake(t, f.goBin, `#!/bin/sh
printf 'go %s\n' "$*" >> "$(dirname "$0")/go-args"
out=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then out="$arg"; fi
  prev="$arg"
done
[ -n "$out" ] || exit 3
mkdir -p "$(dirname "$out")"
printf '#!/bin/sh\nexit 0\n' > "$out"
chmod 0755 "$out"
`)
	return f
}

func (f *fakeBuildTools) run(t *testing.T, extraEnv []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{helperScriptPath(t)}, args...)...)
	cmd.Env = append(os.Environ(),
		"ARVEDEPLOY_BUILD_DIRECT=1",
		"ARVEDEPLOY_BUILDS_ROOT="+f.builds,
		"ARVEDEPLOY_GIT_BIN="+f.git,
		"ARVEDEPLOY_NPM_BIN="+f.npm,
		"ARVEDEPLOY_GO_BIN="+f.goBin,
		"ARVEDEPLOY_CURL_BIN="+f.curl,
		"ARVEDEPLOY_PHP_BIN="+f.php,
		"FAKE_CAPTURE="+f.capture,
		"FAKE_SHA="+testSHA,
		"PATH="+f.bin+":"+os.Getenv("PATH"),
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestBuildHelperChecksOutExactSHAAndRunsStaticBuild(t *testing.T) {
	f := newFakeBuildTools(t)
	token := strings.Repeat("t", 40)
	tokenFile := filepath.Join(f.builds, "p1", "token")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, nil, "checkout", f.workspace, "https://github.com/acme/web.git", testSHA, tokenFile); err != nil {
		t.Fatalf("checkout failed: %v: %s", err, out)
	}
	captured, err := os.ReadFile(f.capture)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(captured), "AUTHORIZATION: basic ") {
		t.Fatalf("token was not passed through git config: %q", captured)
	}
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Fatalf("token file should be removed after checkout: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.workspace, "package.json"), []byte("{}"), 0o640); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, nil, "run", f.workspace, "react-static", "dist", "."); err != nil {
		t.Fatalf("build failed: %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(f.workspace, "dist", "index.html")); err != nil {
		t.Fatalf("static output missing: %v", err)
	}
}

func TestBuildHelperInstallsDevDependenciesForNodeBuilds(t *testing.T) {
	f := newFakeBuildTools(t)
	if err := os.WriteFile(filepath.Join(f.workspace, "package.json"), []byte("{}"), 0o640); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, nil, "run", f.workspace, "react-static", "dist", "."); err != nil {
		t.Fatalf("build failed: %v: %s", err, out)
	}
	calls, _ := os.ReadFile(filepath.Join(f.workspace, ".npm-calls"))
	if !strings.Contains(string(calls), "install --include=dev") {
		t.Fatalf("npm must install devDependencies (NODE_ENV=production skips them): %q", calls)
	}
}

func TestBuildHelperAssemblesNextJSStandaloneApp(t *testing.T) {
	f := newFakeBuildTools(t)
	for name, body := range map[string]string{"package.json": "{}", "next.config.js": "module.exports={output:'standalone'}"} {
		if err := os.WriteFile(filepath.Join(f.workspace, name), []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := f.run(t, nil, "run", f.workspace, "nextjs-node", "", ""); err != nil {
		t.Fatalf("build failed: %v: %s", err, out)
	}
	app := filepath.Join(f.workspace, "out", "app")
	for _, rel := range []string{"server.js", "node_modules/next/index.js", ".next/static/chunks/main.js", "public/favicon.ico"} {
		if _, err := os.Stat(filepath.Join(app, rel)); err != nil {
			t.Errorf("standalone app is missing %s: %v", rel, err)
		}
	}
	launcher, err := os.ReadFile(filepath.Join(app, "start"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"HOSTNAME=127.0.0.1", "exec node server.js", "/node/bin:"} {
		if !strings.Contains(string(launcher), want) {
			t.Errorf("launcher missing %q:\n%s", want, launcher)
		}
	}
	if fi, _ := os.Stat(filepath.Join(app, "start")); fi.Mode().Perm()&0o111 == 0 {
		t.Error("launcher must be executable")
	}
}

func TestBuildHelperRejectsNextJSWithoutStandaloneOutput(t *testing.T) {
	f := newFakeBuildTools(t)
	if err := os.WriteFile(filepath.Join(f.workspace, "package.json"), []byte("{}"), 0o640); err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, nil, "run", f.workspace, "nextjs-node", "", "")
	if err == nil || !strings.Contains(out, "output: 'standalone'") {
		t.Fatalf("expected a clear standalone error, got %v: %s", err, out)
	}
}

func TestBuildHelperRunsGoBuildAndCleansUp(t *testing.T) {
	f := newFakeBuildTools(t)
	if err := os.WriteFile(filepath.Join(f.workspace, "go.mod"), []byte("module example.com/app\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.workspace, "cmd", "app"), 0o750); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, nil, "run", f.workspace, "go-binary", "", "./cmd/app"); err != nil {
		t.Fatalf("build failed: %v: %s", err, out)
	}
	if info, err := os.Stat(filepath.Join(f.workspace, "out", "app")); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("go binary missing or not executable: %v", err)
	}
	if out, err := f.run(t, nil, "cleanup", f.workspace); err != nil {
		t.Fatalf("cleanup failed: %v: %s", err, out)
	}
	if _, err := os.Stat(f.workspace); !os.IsNotExist(err) {
		t.Fatalf("workspace was not removed: %v", err)
	}
}

func TestBuildHelperResolveRequiresPublicOrToken(t *testing.T) {
	f := newFakeBuildTools(t)
	out, err := f.run(t, nil, "resolve", "https://github.com/acme/web.git", "main", "-")
	if err != nil {
		t.Fatalf("resolve failed: %v: %s", err, out)
	}
	if strings.TrimSpace(out) != testSHA {
		t.Fatalf("unexpected resolve output %q", out)
	}
}

func TestBuildHelperRejectsUnsafeInputs(t *testing.T) {
	f := newFakeBuildTools(t)
	outside := t.TempDir()
	worldToken := filepath.Join(f.builds, "p1", "world-token")
	if err := os.WriteFile(worldToken, []byte(strings.Repeat("t", 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideToken := filepath.Join(outside, "token")
	if err := os.WriteFile(outsideToken, []byte(strings.Repeat("t", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	hardSource := filepath.Join(f.builds, "p1", "hard-source")
	hardToken := filepath.Join(f.builds, "p1", "hard-token")
	if err := os.WriteFile(hardSource, []byte(strings.Repeat("t", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(hardSource, hardToken); err != nil {
		t.Fatalf("create hardlink: %v", err)
	}
	cases := []struct {
		name string
		args []string
	}{
		{"unknown", []string{"exec", "x"}},
		{"workspace outside root", []string{"run", outside, "react-static", "dist", "."}},
		{"bad repo url", []string{"resolve", "https://evil.example/acme/web.git", "main", "-"}},
		{"bad sha", []string{"checkout", f.workspace, "https://github.com/acme/web.git", "abc", "-"}},
		{"bad branch", []string{"resolve", "https://github.com/acme/web.git", "-evil", "-"}},
		{"double-dot branch", []string{"resolve", "https://github.com/acme/web.git", "a..b", "-"}},
		{"empty branch segment", []string{"resolve", "https://github.com/acme/web.git", "a//b", "-"}},
		{"bad preset", []string{"run", f.workspace, "nextjs-node", "dist", "."}},
		{"traversal output", []string{"run", f.workspace, "react-static", "../dist", "."}},
		{"absolute target", []string{"run", f.workspace, "go-binary", "", "/tmp/app"}},
		{"world-readable token", []string{"checkout", f.workspace, "https://github.com/acme/web.git", testSHA, worldToken}},
		{"token outside root", []string{"checkout", f.workspace, "https://github.com/acme/web.git", testSHA, outsideToken}},
		{"hardlinked token", []string{"checkout", f.workspace, "https://github.com/acme/web.git", testSHA, hardToken}},
		{"cleanup root", []string{"cleanup", f.builds}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := f.run(t, nil, tc.args...); err == nil {
				t.Fatalf("expected rejection, got success: %s", out)
			}
		})
	}
}

func TestBuildHelperSandboxHasHardening(t *testing.T) {
	f := newFakeBuildTools(t)
	if err := os.WriteFile(filepath.Join(f.workspace, "package.json"), []byte("{}"), 0o640); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(f.root, "systemd-args")
	runBin := filepath.Join(f.bin, "systemd-run")
	writeFake(t, runBin, `#!/bin/sh
printf '%s\n' "$*" >> "`+capture+`"
`)

	// Force the systemd path and point it at a fake runner. The build output is
	// absent because the fake runner does not build, so the command may fail;
	// only the rendered sandbox properties are under test.
	_, _ = f.run(t, []string{"ARVEDEPLOY_BUILD_DIRECT=0", "ARVEDEPLOY_SYSTEMD_RUN=" + runBin},
		"run", f.workspace, "react-static", "dist", ".")
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("systemd-run was not invoked: %v", err)
	}
	got := string(raw)
	for _, want := range []string{
		"--property=DynamicUser=yes",
		"--property=User=arvedeploy-b-",
		"--property=SupplementaryGroups=arvedeploy-apps",
		"--property=BindPaths=" + f.workspace,
		"--property=TemporaryFileSystem=" + f.builds + ":ro",
		"--property=InaccessiblePaths=-/etc/arvedeploy",
		"--property=ProtectProc=invisible",
		"--property=NoNewPrivileges=yes",
		"--property=ProtectSystem=strict",
		"--property=CapabilityBoundingSet=",
		"--property=PrivateIPC=yes",
		"--property=RemoveIPC=yes",
		"--property=ReadWritePaths=" + f.workspace,
		"--property=MemoryMax=",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("systemd-run args missing %q:\n%s", want, got)
		}
	}
}

// A monorepo keeps the Go module in a subfolder (backend/go.mod); the helper
// builds from that module with "go build -C".
func TestBuildHelperBuildsGoModuleInSubfolder(t *testing.T) {
	f := newFakeBuildTools(t)
	if err := os.MkdirAll(filepath.Join(f.workspace, "backend", "cmd", "server"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.workspace, "backend", "go.mod"), []byte("module example.com/leadgen\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, nil, "run", f.workspace, "go-binary", "", "./backend/cmd/server"); err != nil {
		t.Fatalf("build failed: %v: %s", err, out)
	}
	capture, _ := os.ReadFile(filepath.Join(filepath.Dir(f.goBin), "go-args"))
	if !strings.Contains(string(capture), "build -C "+filepath.Join(f.workspace, "backend")+" ") || !strings.Contains(string(capture), " ./cmd/server") {
		t.Fatalf("unexpected go invocation: %s", capture)
	}
	if _, err := os.Stat(filepath.Join(f.workspace, "out", "app")); err != nil {
		t.Fatal("binary missing")
	}
	if out, err := f.run(t, nil, "run", f.workspace, "go-binary", "", "./frontend"); err == nil || !strings.Contains(out, "not found") {
		t.Fatalf("missing package accepted: %v %s", err, out)
	}
}

// A Go project can ship its frontend: output_dir (frontend/dist) is built
// with npm in frontend/ before the Go build.
func TestBuildHelperBuildsGoWithFrontend(t *testing.T) {
	f := newFakeBuildTools(t)
	for _, d := range []string{"backend/cmd/server", "frontend"} {
		if err := os.MkdirAll(filepath.Join(f.workspace, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(f.workspace, "backend", "go.mod"), []byte("module x\n"), 0o640)
	_ = os.WriteFile(filepath.Join(f.workspace, "frontend", "package.json"), []byte(`{"scripts":{"build":"x"}}`), 0o640)
	if out, err := f.run(t, nil, "run", f.workspace, "go-binary", "frontend/dist", "./backend/cmd/server"); err != nil {
		t.Fatalf("build failed: %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(f.workspace, "frontend", "dist", "index.html")); err != nil {
		t.Fatal("frontend not built in frontend/")
	}
	if _, err := os.Stat(filepath.Join(f.workspace, "dist")); err == nil {
		t.Fatal("frontend built at the repository root")
	}
	if out, err := f.run(t, nil, "run", f.workspace, "go-binary", "web/dist", "./backend/cmd/server"); err == nil || !strings.Contains(out, "package.json not found") {
		t.Fatalf("missing frontend accepted: %v %s", err, out)
	}
}

func TestBuildHelperSuggestsGoModuleFolder(t *testing.T) {
	f := newFakeBuildTools(t)
	if err := os.MkdirAll(filepath.Join(f.workspace, "backend", "cmd", "server"), 0o750); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(f.workspace, "backend", "go.mod"), []byte("module x\n"), 0o640)
	out, err := f.run(t, nil, "run", f.workspace, "go-binary", "", ".")
	if err == nil || !strings.Contains(out, "found a Go module in: backend") || !strings.Contains(out, "./backend/cmd/<name>") {
		t.Fatalf("expected a hint, got %v: %s", err, out)
	}
}

func TestBuildHelperUsesRequestedNodeVersion(t *testing.T) {
	f := newFakeBuildTools(t)
	for name, body := range map[string]string{"package.json": "{}", "next.config.js": "module.exports={output:'standalone'}"} {
		if err := os.WriteFile(filepath.Join(f.workspace, name), []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := f.run(t, nil, "run", f.workspace, "nextjs-node", "", "", "node=18.20.4"); err != nil {
		t.Fatalf("build failed: %v: %s", err, out)
	}
	launcher, err := os.ReadFile(filepath.Join(f.workspace, "out", "app", "start"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(launcher), "/versions/node-18.20.4/bin:") {
		t.Fatalf("launcher must run the Node.js the app was built with:\n%s", launcher)
	}
	for _, bad := range [][]string{
		{"node=18;rm"}, {"node=18"}, {"go=2.0.0"}, {"php=8.3.1"}, {"ruby=3.3.0"},
		{"go=1.22.3", "node=18.20.4", "php=1.4.0", "go=1.23.0"},
	} {
		args := append([]string{"run", f.workspace, "nextjs-node", "", ""}, bad...)
		if out, err := f.run(t, nil, args...); err == nil {
			t.Errorf("%v: expected rejection, got success: %s", bad, out)
		}
	}
}

func TestBuildHelperHints(t *testing.T) {
	f := newFakeBuildTools(t)
	write := func(rel, body string) {
		p := filepath.Join(f.workspace, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	write("backend/go.mod", "module x\n\ngo 1.28 // newest\n\ntoolchain go1.28.2\n")
	write("backend/cmd/api/main.go", "package main\n")
	write("web/.nvmrc", "# pinned\nv18\n")
	write("web/package.json", "{\n \"engines\": {\n  \"npm\": \">=9\",\n  \"node\": \">=18 <21\"\n }\n}\n")
	out, err := f.run(t, nil, "hints", f.workspace, "go-binary", "web/dist", "./backend/cmd/api")
	if err != nil {
		t.Fatalf("hints failed: %v: %s", err, out)
	}
	want := "go=1.28\ngo_toolchain=1.28.2\npackage_json=1\nnode_file=v18\nnode_engines=>=18 <21\n"
	if out != want {
		t.Fatalf("hints:\n%s\nwant:\n%s", out, want)
	}
	// Files that lead outside the checkout are never read.
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("{\"engines\":{\"node\":\"12345\"}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(f.workspace, "package.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(f.workspace, ".nvmrc")); err != nil {
		t.Fatal(err)
	}
	out, err = f.run(t, nil, "hints", f.workspace, "react-static", "dist", ".")
	if err != nil {
		t.Fatalf("hints failed: %v: %s", err, out)
	}
	if strings.Contains(out, "12345") || strings.Contains(out, "package_json") {
		t.Fatalf("hints followed a symlink:\n%s", out)
	}
}
