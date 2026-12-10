package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDetectFrom(t *testing.T) {
	cases := []struct {
		name  string
		in    RepoFiles
		want  string
		check func(*Detection) bool
	}{
		{"laravel11", RepoFiles{Root: map[string]string{"composer.json": "file", "package.json": "file"}, Files: map[string]string{
			"composer.json": `{"require":{"laravel/framework":"^11.0"}}`, "package.json": `{"devDependencies":{"vite":"^5"}}`,
			"bootstrap/app.php": `->withRouting(web: __DIR__.'/../routes/web.php', health: '/up')`}},
			"laravel", func(d *Detection) bool { return d.HealthCheckPath == "/up" && d.Framework == "Laravel 11" }},
		{"laravel10", RepoFiles{Root: map[string]string{"composer.json": "file"}, Files: map[string]string{"composer.json": `{"require":{"laravel/framework":"^10.10"}}`}},
			"laravel", func(d *Detection) bool { return d.HealthCheckPath == "/" }},
		{"wp-full", RepoFiles{Root: map[string]string{"wp-content": "dir", "wp-admin": "dir", "index.php": "file"}}, "wordpress", nil},
		{"wp-content-only", RepoFiles{Root: map[string]string{"themes": "dir", "plugins": "dir"}}, "wordpress", nil},
		{"next-standalone", RepoFiles{Root: map[string]string{"package.json": "file"}, Files: map[string]string{
			"package.json": `{"dependencies":{"next":"15","react":"19"}}`, "next.config.mjs": `export default { output: 'standalone' }`}},
			"nextjs-node", func(d *Detection) bool { return len(d.Notes) == 0 }},
		{"next-missing-standalone", RepoFiles{Root: map[string]string{"package.json": "file"}, Files: map[string]string{
			"package.json": `{"dependencies":{"next":"15"}}`}}, "nextjs-node", func(d *Detection) bool { return len(d.Notes) == 1 }},
		{"next-export", RepoFiles{Root: map[string]string{"package.json": "file"}, Files: map[string]string{
			"package.json": `{"dependencies":{"next":"15"}}`, "next.config.js": `module.exports = { output: "export" }`}},
			"react-static", func(d *Detection) bool { return d.OutputDir == "out" }},
		{"vite-react", RepoFiles{Root: map[string]string{"package.json": "file"}, Files: map[string]string{
			"package.json": `{"dependencies":{"react":"18"},"devDependencies":{"vite":"5"}}`}},
			"react-static", func(d *Detection) bool { return d.OutputDir == "dist" && d.Framework == "Vite + React" }},
		{"cra", RepoFiles{Root: map[string]string{"package.json": "file"}, Files: map[string]string{
			"package.json": `{"dependencies":{"react-scripts":"5"}}`}}, "react-static", func(d *Detection) bool { return d.OutputDir == "build" }},
		{"go-root", RepoFiles{Root: map[string]string{"go.mod": "file", "main.go": "file"}}, "go-binary", func(d *Detection) bool { return d.BuildTarget == "." }},
		{"go-cmd", RepoFiles{Root: map[string]string{"go.mod": "file", "cmd": "dir"}, CmdDirs: []string{"server"}}, "go-binary",
			func(d *Detection) bool { return d.BuildTarget == "./cmd/server" }},
		{"unknown", RepoFiles{Root: map[string]string{"README.md": "file"}}, "", nil},
	}
	for _, c := range cases {
		if c.in.Files == nil {
			c.in.Files = map[string]string{}
		}
		d := DetectFrom(c.in)
		if c.want == "" {
			if d != nil {
				t.Errorf("%s: expected nothing, got %+v", c.name, d)
			}
			continue
		}
		if d == nil || d.Preset != c.want || (c.check != nil && !c.check(d)) {
			t.Errorf("%s: got %+v", c.name, d)
		}
	}
}

func TestDetectRepoReadsGitHub(t *testing.T) {
	file := func(s string) map[string]string {
		return map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(s))}
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "main" {
			w.WriteHeader(404)
			return
		}
		switch strings.TrimPrefix(r.URL.Path, "/repos/acme/shop/contents/") {
		case "":
			_ = json.NewEncoder(w).Encode([]RepoEntry{{"composer.json", "file"}, {"bootstrap", "dir"}, {"package.json", "file"}})
		case "composer.json":
			_ = json.NewEncoder(w).Encode(file(`{"require":{"laravel/framework":"^11.9"}}`))
		case "package.json":
			_ = json.NewEncoder(w).Encode(file(`{"devDependencies":{"vite":"^5"}}`))
		case "bootstrap/app.php":
			_ = json.NewEncoder(w).Encode(file(`health: '/up',`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer gh.Close()
	d, err := New(gh.URL).DetectRepo(context.Background(), "", "acme", "shop", "main")
	if err != nil || d.Preset != "laravel" || d.HealthCheckPath != "/up" {
		t.Fatalf("got %+v %v", d, err)
	}
	if _, err := New(gh.URL).DetectRepo(context.Background(), "", "acme", "../x", "main"); err == nil {
		t.Fatal("invalid repo accepted")
	}
}

func TestDetectRepoMonorepo(t *testing.T) {
	file := func(s string) map[string]string {
		return map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(s))}
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/repos/acme/leadgen/contents/") {
		case "":
			_ = json.NewEncoder(w).Encode([]RepoEntry{{"backend", "dir"}, {"frontend", "dir"}, {"Makefile", "file"}})
		case "backend":
			_ = json.NewEncoder(w).Encode([]RepoEntry{{"go.mod", "file"}, {"cmd", "dir"}, {"internal", "dir"}})
		case "backend/cmd":
			_ = json.NewEncoder(w).Encode([]RepoEntry{{"server", "dir"}})
		case "frontend/package.json":
			_ = json.NewEncoder(w).Encode(file(`{"scripts":{"build":"node scripts/build.mjs"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer gh.Close()
	d, err := New(gh.URL).DetectRepo(context.Background(), "", "acme", "leadgen", "")
	if err != nil || d.Preset != "go-binary" || d.BuildTarget != "./backend/cmd/server" || d.OutputDir != "frontend/dist" {
		t.Fatalf("got %+v %v", d, err)
	}
}
