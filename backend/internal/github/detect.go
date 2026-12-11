package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Detection is the suggested project configuration for a repository.
type Detection struct {
	Preset          string   `json:"preset"`
	Framework       string   `json:"framework"`
	OutputDir       string   `json:"output_dir,omitempty"`
	BuildTarget     string   `json:"build_target,omitempty"`
	HealthCheckPath string   `json:"health_check_path,omitempty"`
	Notes           []string `json:"notes,omitempty"`
}

// RepoEntry is one item of a repository directory listing.
type RepoEntry struct {
	Name string `json:"name"`
	Type string `json:"type"` // file, dir
}

func repoPath(owner, name, p string) (string, error) {
	if err := validateRepoPart(owner); err != nil {
		return "", err
	}
	if err := validateRepoPart(name); err != nil {
		return "", err
	}
	segs := []string{}
	for _, s := range strings.Split(strings.Trim(p, "/"), "/") {
		if s == "" {
			continue
		}
		if s == "." || s == ".." {
			return "", errors.New("invalid path")
		}
		segs = append(segs, url.PathEscape(s))
	}
	return "/repos/" + owner + "/" + name + "/contents/" + strings.Join(segs, "/"), nil
}

// RepoDir lists a directory of the repository at ref.
func (c *Client) RepoDir(ctx context.Context, token, owner, name, dir, ref string) ([]RepoEntry, error) {
	path, err := repoPath(owner, name, dir)
	if err != nil {
		return nil, err
	}
	var out []RepoEntry
	q := url.Values{}
	if ref != "" {
		q.Set("ref", ref)
	}
	if _, err := c.get(ctx, token, path, q, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// RepoFile returns a (small) text file of the repository at ref.
func (c *Client) RepoFile(ctx context.Context, token, owner, name, file, ref string) (string, error) {
	path, err := repoPath(owner, name, file)
	if err != nil {
		return "", err
	}
	var out struct {
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	q := url.Values{}
	if ref != "" {
		q.Set("ref", ref)
	}
	if _, err := c.get(ctx, token, path, q, &out); err != nil {
		return "", err
	}
	if out.Encoding != "base64" {
		return "", errors.New("unsupported file encoding")
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(out.Content, "\n", ""))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// DetectRepo inspects a repository and suggests a preset. It reads the root
// listing and at most a few small files.
func (c *Client) DetectRepo(ctx context.Context, token, owner, name, ref string) (*Detection, error) {
	root, err := c.RepoDir(ctx, token, owner, name, "", ref)
	if err != nil {
		return nil, err
	}
	in := RepoFiles{Root: map[string]string{}, Files: map[string]string{}, RepoName: name}
	for _, e := range root {
		in.Root[e.Name] = e.Type
	}
	read := func(p string) {
		if s, err := c.RepoFile(ctx, token, owner, name, p, ref); err == nil {
			in.Files[p] = s
		}
	}
	for _, f := range []string{"composer.json", "package.json"} {
		if in.Root[f] == "file" {
			read(f)
		}
	}
	if strings.Contains(in.Files["composer.json"], `"laravel/framework"`) {
		read("bootstrap/app.php")
	}
	if pkgHas(in.Files["package.json"], "next") {
		for _, f := range []string{"next.config.js", "next.config.mjs", "next.config.ts", "next.config.cjs"} {
			if in.Root[f] == "file" {
				read(f)
				break
			}
		}
	}
	if in.Root["go.mod"] == "file" && in.Root["main.go"] != "file" && in.Root["cmd"] == "dir" {
		if list, err := c.RepoDir(ctx, token, owner, name, "cmd", ref); err == nil {
			for _, e := range list {
				if e.Type == "dir" {
					in.CmdDirs = append(in.CmdDirs, e.Name)
				}
			}
		}
		in.CmdMain = c.readCmdMains(ctx, token, owner, name, ref, "", in.CmdDirs)
	}
	if in.Root["go.mod"] == "file" && in.Root["package.json"] != "file" {
		c.findEmbeddedFrontend(ctx, token, owner, name, ref, &in)
	}
	d := DetectFrom(in)
	if d == nil {
		d = c.detectMonorepo(ctx, token, owner, name, ref, in.Root)
	}
	if d == nil {
		return nil, ErrNotFound
	}
	return d, nil
}

// detectMonorepo looks for a Go module in a common backend folder and a web
// frontend next to it (backend/ + frontend/).
func (c *Client) detectMonorepo(ctx context.Context, token, owner, name, ref string, root map[string]string) *Detection {
	for _, dir := range []string{"backend", "server", "api", "app", "go"} {
		if root[dir] != "dir" {
			continue
		}
		list, err := c.RepoDir(ctx, token, owner, name, dir, ref)
		if err != nil {
			continue
		}
		sub := RepoFiles{Root: map[string]string{}, Files: map[string]string{}, RepoName: name}
		for _, e := range list {
			sub.Root[e.Name] = e.Type
		}
		if sub.Root["go.mod"] != "file" {
			continue
		}
		if sub.Root["main.go"] != "file" && sub.Root["cmd"] == "dir" {
			if cmds, err := c.RepoDir(ctx, token, owner, name, dir+"/cmd", ref); err == nil {
				for _, e := range cmds {
					if e.Type == "dir" {
						sub.CmdDirs = append(sub.CmdDirs, e.Name)
					}
				}
			}
			sub.CmdMain = c.readCmdMains(ctx, token, owner, name, ref, dir+"/", sub.CmdDirs)
		}
		d := DetectFrom(sub)
		if d == nil || d.Preset != "go-binary" {
			continue
		}
		if d.BuildTarget == "." {
			d.BuildTarget = "./" + dir
		} else {
			d.BuildTarget = "./" + dir + "/" + strings.TrimPrefix(d.BuildTarget, "./")
		}
		d.Framework = "Go (" + dir + "/)"
		for _, fe := range []string{"frontend", "web", "client", "ui"} {
			if root[fe] != "dir" {
				continue
			}
			if pkg, err := c.RepoFile(ctx, token, owner, name, fe+"/package.json", ref); err == nil && parsePkg(pkg).Scripts["build"] != "" {
				out := "dist"
				if pkgHas(pkg, "react-scripts") {
					out = "build"
				}
				d.OutputDir = fe + "/" + out
				d.Framework = "Go (" + dir + "/) + frontend (" + fe + "/)"
				d.Notes = append([]string{"Frontend " + fe + "/ di-build dan disertakan sebagai folder public/ di samping aplikasi; arahkan aplikasi ke folder itu."}, d.Notes...)
				break
			}
		}
		return d
	}
	return nil
}

// RepoFiles is what DetectFrom looks at: the root listing (name -> type),
// fetched file contents, and the directories under cmd/ for Go.
type RepoFiles struct {
	Root    map[string]string
	Files   map[string]string
	CmdDirs []string
	// CmdMain is the main package source of each cmd/ program. It is read only
	// when there are several programs, to tell the server apart from tools.
	CmdMain map[string]string
	// RepoName is the repository name, a hint when programs look alike.
	RepoName string
	// EmbeddedFrontend is a folder with a package.json build script and Go
	// files (go:embed of its build output), so it must be built before Go.
	EmbeddedFrontend string
}

// maxCmdMains bounds how many cmd/ programs detection reads.
const maxCmdMains = 12

// readCmdMains reads the main package of every program under base+"cmd/"
// when there is more than one, so DetectFrom can pick the server.
func (c *Client) readCmdMains(ctx context.Context, token, owner, name, ref, base string, dirs []string) map[string]string {
	if len(dirs) < 2 {
		return nil
	}
	out := map[string]string{}
	for i, d := range dirs {
		if i >= maxCmdMains {
			break
		}
		dir := base + "cmd/" + d
		if src, err := c.RepoFile(ctx, token, owner, name, dir+"/main.go", ref); err == nil {
			out[d] = src
			continue
		}
		list, err := c.RepoDir(ctx, token, owner, name, dir, ref)
		if err != nil {
			continue
		}
		reads := 0
		for _, e := range list {
			if e.Type != "file" || !strings.HasSuffix(e.Name, ".go") || strings.HasSuffix(e.Name, "_test.go") {
				continue
			}
			if reads++; reads > 3 {
				break
			}
			if src, err := c.RepoFile(ctx, token, owner, name, dir+"/"+e.Name, ref); err == nil && strings.Contains(src, "package main") {
				out[d] += src + "\n"
			}
		}
	}
	return out
}

// findEmbeddedFrontend looks for a web folder next to a root go.mod that has a
// package.json build script and Go files, i.e. a frontend the Go binary embeds.
func (c *Client) findEmbeddedFrontend(ctx context.Context, token, owner, name, ref string, in *RepoFiles) {
	for _, fe := range []string{"web", "frontend", "client", "ui"} {
		if in.Root[fe] != "dir" {
			continue
		}
		list, err := c.RepoDir(ctx, token, owner, name, fe, ref)
		if err != nil {
			continue
		}
		hasPkg, hasGo := false, false
		for _, e := range list {
			if e.Type != "file" {
				continue
			}
			if e.Name == "package.json" {
				hasPkg = true
			}
			if strings.HasSuffix(e.Name, ".go") && !strings.HasSuffix(e.Name, "_test.go") {
				hasGo = true
			}
		}
		if !hasPkg || !hasGo {
			continue
		}
		pkg, err := c.RepoFile(ctx, token, owner, name, fe+"/package.json", ref)
		if err != nil || parsePkg(pkg).Scripts["build"] == "" {
			continue
		}
		in.Files[fe+"/package.json"] = pkg
		in.EmbeddedFrontend = fe
		return
	}
}

var (
	readsPortEnv = regexp.MustCompile(`["'\x60]PORT["'\x60]`)
	servesHTTP   = regexp.MustCompile(`ListenAndServe|\bhttp\.Serve\(|\.Serve\(\s*\w+|\bnet\.Listen\(|\.Run\(\s*"|\.Start\(\s*"`)
	windowsOnly  = regexp.MustCompile(`(?m)^//go:build\s+windows\s*$`)
	healthLit    = regexp.MustCompile(`"(/healthz|/api/health|/health|/api/healthz)"`)
)

// serverNames are cmd/ names that usually hold the web server.
var serverNames = map[string]bool{"server": true, "api": true, "web": true, "app": true, "http": true, "serve": true, "backend": true, "main": true}

// toolWords are cmd/ name parts that usually mean a helper, not the server.
var toolWords = []string{"windows", "darwin", "cli", "tool", "tools", "check", "migrate", "migration", "seed", "worker", "cron", "gen", "generate", "script", "bench", "debug"}

type cmdChoice struct {
	dir    string
	score  int
	port   bool
	serves bool
	health string
}

// scoreCmd rates how likely a cmd/ program is the deployable web server.
func scoreCmd(dir, src, repo string) cmdChoice {
	c := cmdChoice{dir: dir}
	if src != "" {
		if windowsOnly.MatchString(src) {
			c.score -= 5
		}
		if servesHTTP.MatchString(src) {
			c.serves = true
			c.score += 2
		}
		if readsPortEnv.MatchString(src) {
			c.port = true
			c.score += 3
		}
		if m := healthLit.FindStringSubmatch(src); m != nil {
			c.health = m[1]
		}
	}
	name := strings.ToLower(dir)
	if serverNames[name] || (repo != "" && name == strings.ToLower(repo)) {
		c.score++
	}
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
		for _, w := range toolWords {
			if part == w || (len(part) > len(w) && strings.HasSuffix(part, w)) {
				c.score -= 2
			}
		}
	}
	return c
}

// pickCmd chooses the server among several cmd/ programs. ok is false when
// the programs cannot be told apart, so the user is asked to choose.
func pickCmd(dirs []string, mains map[string]string, repo string) (cmdChoice, bool) {
	sorted := append([]string(nil), dirs...)
	sort.Strings(sorted)
	best := cmdChoice{dir: sorted[0], score: -1 << 30}
	tie := false
	for _, d := range sorted {
		c := scoreCmd(d, mains[d], repo)
		switch {
		case c.score > best.score:
			best, tie = c, false
		case c.score == best.score:
			tie = true
		}
	}
	return best, !tie && best.score > 0
}

type packageJSON struct {
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
	Scripts         map[string]string `json:"scripts"`
}

func parsePkg(s string) packageJSON {
	var p packageJSON
	_ = json.Unmarshal([]byte(s), &p)
	return p
}

func pkgHas(s, dep string) bool {
	p := parsePkg(s)
	_, a := p.Dependencies[dep]
	_, b := p.DevDependencies[dep]
	return a || b
}

var (
	nextExport     = regexp.MustCompile(`output\s*:\s*['"]export['"]`)
	nextStandalone = regexp.MustCompile(`output\s*:\s*['"]standalone['"]`)
	laravelVersion = regexp.MustCompile(`"laravel/framework"\s*:\s*"[^\d]*(\d+)`)
)

// DetectFrom chooses a preset from repository facts. It returns nil when
// nothing supported was recognised.
func DetectFrom(in RepoFiles) *Detection {
	has := func(n, typ string) bool { return in.Root[n] == typ }

	if composer := in.Files["composer.json"]; strings.Contains(composer, `"laravel/framework"`) {
		d := &Detection{Preset: "laravel", Framework: "Laravel", HealthCheckPath: "/"}
		if m := laravelVersion.FindStringSubmatch(composer); m != nil {
			d.Framework = "Laravel " + m[1]
		}
		if strings.Contains(in.Files["bootstrap/app.php"], "health:") {
			d.HealthCheckPath = "/up"
		}
		return d
	}

	if has("wp-content", "dir") || has("wp-includes", "dir") || has("wp-config-sample.php", "file") {
		return &Detection{Preset: "wordpress", Framework: "WordPress", HealthCheckPath: "/arvedeploy-health.php"}
	}
	if (has("themes", "dir") || has("plugins", "dir")) && !has("package.json", "file") && !has("go.mod", "file") {
		return &Detection{
			Preset: "wordpress", Framework: "WordPress (isi wp-content)", HealthCheckPath: "/arvedeploy-health.php",
			Notes: []string{"Repo berisi tema/plugin saja; inti WordPress diunduh saat deploy."},
		}
	}

	if pkg := in.Files["package.json"]; pkg != "" {
		p := parsePkg(pkg)
		switch {
		case pkgHas(pkg, "next"):
			cfg := ""
			for k, v := range in.Files {
				if strings.HasPrefix(k, "next.config.") {
					cfg = v
				}
			}
			if nextExport.MatchString(cfg) {
				return &Detection{Preset: "react-static", Framework: "Next.js (static export)", OutputDir: "out", HealthCheckPath: "/"}
			}
			d := &Detection{Preset: "nextjs-node", Framework: "Next.js", HealthCheckPath: "/"}
			if !nextStandalone.MatchString(cfg) {
				d.Notes = append(d.Notes, "Tambahkan output: 'standalone' di next.config agar bisa dijalankan.")
			}
			return d
		case pkgHas(pkg, "vite"):
			name := "Vite"
			switch {
			case pkgHas(pkg, "react"):
				name = "Vite + React"
			case pkgHas(pkg, "vue"):
				name = "Vite + Vue"
			case pkgHas(pkg, "svelte"):
				name = "Vite + Svelte"
			}
			return &Detection{Preset: "react-static", Framework: name, OutputDir: "dist", HealthCheckPath: "/"}
		case pkgHas(pkg, "react-scripts"):
			return &Detection{Preset: "react-static", Framework: "Create React App", OutputDir: "build", HealthCheckPath: "/"}
		case pkgHas(pkg, "astro"):
			return &Detection{Preset: "react-static", Framework: "Astro", OutputDir: "dist", HealthCheckPath: "/"}
		case pkgHas(pkg, "@vue/cli-service"):
			return &Detection{Preset: "react-static", Framework: "Vue CLI", OutputDir: "dist", HealthCheckPath: "/"}
		case p.Scripts["build"] != "" && !has("go.mod", "file"):
			return &Detection{
				Preset: "react-static", Framework: "Node (npm run build)", OutputDir: "dist", HealthCheckPath: "/",
				Notes: []string{"Periksa folder output hasil build."},
			}
		}
	}

	if has("go.mod", "file") {
		d := &Detection{Preset: "go-binary", Framework: "Go", BuildTarget: ".", HealthCheckPath: "/"}
		if !has("main.go", "file") {
			switch len(in.CmdDirs) {
			case 1:
				d.BuildTarget = "./cmd/" + in.CmdDirs[0]
				if m := healthLit.FindStringSubmatch(in.CmdMain[in.CmdDirs[0]]); m != nil {
					d.HealthCheckPath = m[1]
				}
			case 0:
			default:
				pick, ok := pickCmd(in.CmdDirs, in.CmdMain, in.RepoName)
				d.BuildTarget = "./cmd/" + pick.dir
				if pick.health != "" {
					d.HealthCheckPath = pick.health
				}
				if ok {
					why := []string{}
					if pick.serves {
						why = append(why, "membuka server HTTP")
					}
					if pick.port {
						why = append(why, "membaca PORT")
					}
					reason := "namanya paling cocok untuk server"
					if len(why) > 0 {
						reason = strings.Join(why, " dan ")
					}
					d.Notes = append(d.Notes, "Ada beberapa program di cmd/; dipilih cmd/"+pick.dir+" karena "+reason+". Ganti Package Go bila salah.")
				} else {
					d.Notes = append(d.Notes, "Ada beberapa program di cmd/; pilih package Go yang benar.")
				}
			}
		}
		if fe := in.EmbeddedFrontend; fe != "" {
			out := "dist"
			if pkgHas(in.Files[fe+"/package.json"], "react-scripts") {
				out = "build"
			}
			d.OutputDir = fe + "/" + out
			d.Framework = "Go + frontend (" + fe + "/)"
			d.Notes = append(d.Notes, "Frontend "+fe+"/ di-build sebelum go build karena paket Go di dalamnya menanam hasil build-nya.")
		}
		d.Notes = append(d.Notes, "Server harus listen di port dari PORT (atau isi variabelnya di Environment dengan 127.0.0.1:${PORT}) dan menjawab health check dengan HTTP 200.")
		return d
	}

	if has("index.html", "file") && has("package.json", "file") {
		return &Detection{Preset: "react-static", Framework: "Static", OutputDir: "dist", HealthCheckPath: "/"}
	}
	return nil
}
