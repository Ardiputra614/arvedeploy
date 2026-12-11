// Package runtimever chooses the Go, Node.js and PHP (FrankenPHP) versions a
// project is built and run with.
//
// A project uses the server's pinned toolchain unless it asks for something
// else: a version set in the project settings, or what its repository asks
// for (go.mod's go/toolchain lines, .nvmrc or .node-version, package.json's
// engines.node). For Go and for Node.js ranges the pinned version is kept
// whenever it satisfies the repository, so projects that build today keep
// building the same way. Other versions are installed next to the pinned
// ones by scripts/arvedeploy-toolchain ensure-version, which checks each
// download against the checksum its project publishes.
package runtimever

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

// Pinned versions. They must match scripts/arvedeploy-toolchain (a test
// checks this).
const (
	GoPin         = "1.27.5"
	NodePin       = "20.18.1"
	FrankenPHPPin = "1.13.1"
)

var (
	goVersionRe   = regexp.MustCompile(`^1\.[0-9]{1,3}(\.[0-9]{1,3})?$`)
	nodeVersionRe = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3}){0,2}$`)
	phpVersionRe  = regexp.MustCompile(`^1\.[0-9]{1,3}\.[0-9]{1,3}$`)
)

// NormalizeGo validates a Go version set in the project settings: "1.22" or
// "1.22.3", with an optional "go" or "v" prefix. Empty means automatic.
func NormalizeGo(v string) (string, error) {
	v = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "go"), "v")
	if v == "" {
		return "", nil
	}
	if !goVersionRe.MatchString(v) {
		return "", errors.New("Go version must look like 1.22 or 1.22.3")
	}
	return v, nil
}

// NormalizeNode validates a Node.js version set in the project settings:
// "18", "18.20" or "18.20.4". Empty means automatic.
func NormalizeNode(v string) (string, error) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return "", nil
	}
	if !nodeVersionRe.MatchString(v) {
		return "", errors.New("Node.js version must look like 18, 18.20 or 18.20.4")
	}
	if major, _ := strconv.Atoi(strings.SplitN(v, ".", 2)[0]); major < 16 {
		return "", errors.New("Node.js version must be 16 or newer")
	}
	return v, nil
}

// NormalizePHP validates a FrankenPHP release set in the project settings,
// like "1.13.1". Each FrankenPHP release bundles one PHP version. Empty means
// the server's.
func NormalizePHP(v string) (string, error) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return "", nil
	}
	if !phpVersionRe.MatchString(v) {
		return "", errors.New("FrankenPHP version must look like 1.13.1")
	}
	return v, nil
}

// Hints are what the build helper read from the checkout.
type Hints struct {
	Go          string // go.mod "go" line
	GoToolchain string // go.mod "toolchain" line, without "go"
	NodeFile    string // first line of .nvmrc or .node-version
	NodeEngines string // package.json engines.node
	PackageJSON bool
}

// ParseHints reads the helper's key=value lines.
func ParseHints(out string) Hints {
	var h Hints
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "go":
			h.Go = v
		case "go_toolchain":
			h.GoToolchain = v
		case "node_file":
			h.NodeFile = v
		case "node_engines":
			h.NodeEngines = v
		case "package_json":
			h.PackageJSON = v == "1"
		}
	}
	return h
}

// Choice is the exact version per toolchain. Empty means the pinned one.
type Choice struct {
	Go   string
	Node string
	PHP  string
}

// NodeRelease is one entry of nodejs.org/dist/index.json.
type NodeRelease struct {
	Version Version
	LTS     string // codename, empty when not an LTS release
}

// Resolver chooses versions. NodeIndex lists Node.js releases for this host;
// nil uses nodejs.org (cached for an hour).
type Resolver struct {
	NodeIndex func(ctx context.Context) ([]NodeRelease, error)

	mu      sync.Mutex
	cached  []NodeRelease
	fetched time.Time
}

// Settings are the versions set for a project; empty fields are automatic.
type Settings struct {
	Go, Node, PHP string
}

// FromProject returns the project's version settings.
func FromProject(p *models.Project) Settings {
	return Settings{Go: p.GoVersion, Node: p.NodeVersion, PHP: p.PHPVersion}
}

// Needs says which toolchains a build uses.
func Needs(preset models.RuntimePreset, outputDir string, h Hints) (goTool, node, php bool) {
	switch preset {
	case models.PresetGoBinary:
		return true, outputDir != "", false
	case models.PresetReactStatic, models.PresetNextJSNode:
		return false, true, false
	case models.PresetLaravel, models.PresetWordPress:
		return false, h.PackageJSON, true
	}
	return false, false, false
}

// Resolve picks the versions for one build and returns a log line for each
// toolchain the build uses.
func (r *Resolver) Resolve(ctx context.Context, preset models.RuntimePreset, outputDir string, s Settings, h Hints) (Choice, []string, error) {
	var c Choice
	var log []string
	needGo, needNode, needPHP := Needs(preset, outputDir, h)
	if needGo {
		v, line, err := resolveGo(s.Go, h)
		if err != nil {
			return c, log, err
		}
		c.Go = v
		log = append(log, line)
	}
	if needNode {
		v, line, err := r.resolveNode(ctx, s.Node, h)
		if err != nil {
			return c, log, err
		}
		c.Node = v
		log = append(log, line)
	}
	if needPHP {
		v, err := NormalizePHP(s.PHP)
		if err != nil {
			return c, log, err
		}
		if v == "" || v == FrankenPHPPin {
			log = append(log, "PHP: FrankenPHP "+FrankenPHPPin+" (server default)")
		} else {
			c.PHP = v
			log = append(log, "PHP: FrankenPHP "+v+" (set in project settings)")
		}
	}
	return c, log, nil
}

func mustVersion(s string) Version {
	p, err := parsePartial(s)
	if err != nil {
		panic(err)
	}
	return p.v
}

// goRelease turns "1.22" into the name of that release: "1.22.0" from Go
// 1.21 on (earlier first releases were "1.20", "1.19", ...).
func goRelease(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) == 2 {
		if minor, _ := strconv.Atoi(parts[1]); minor >= 21 {
			return v + ".0"
		}
	}
	return v
}

func resolveGo(setting string, h Hints) (string, string, error) {
	v, err := NormalizeGo(setting)
	if err != nil {
		return "", "", err
	}
	if v != "" {
		v = goRelease(v)
		if v == GoPin {
			return "", "Go " + GoPin + " (set in project settings, server default)", nil
		}
		return v, "Go " + v + " (set in project settings)", nil
	}
	req, from := h.GoToolchain, "go.mod toolchain go"+h.GoToolchain
	if req == "" {
		req, from = h.Go, "go.mod go "+h.Go
	}
	if req == "" {
		return "", "Go " + GoPin + " (server default)", nil
	}
	if !goVersionRe.MatchString(req) {
		return "", fmt.Sprintf("Go %s (server default; %s is not a release version)", GoPin, from), nil
	}
	want := mustVersion(goRelease(req))
	if want.Compare(mustVersion(GoPin)) <= 0 {
		return "", fmt.Sprintf("Go %s (server default, meets %s)", GoPin, from), nil
	}
	return goRelease(req), fmt.Sprintf("Go %s (from %s)", goRelease(req), from), nil
}

func (r *Resolver) resolveNode(ctx context.Context, setting string, h Hints) (string, string, error) {
	pin := mustVersion(NodePin)
	v, err := NormalizeNode(setting)
	if err != nil {
		return "", "", err
	}
	if v != "" {
		got, err := r.nodeMatching(ctx, v, pin)
		if err != nil {
			return "", "", fmt.Errorf("Node.js %s from project settings: %w", v, err)
		}
		return pinOr(got), nodeLine(got, "set in project settings"), nil
	}
	if spec := strings.TrimSpace(h.NodeFile); spec != "" {
		got, err := r.nodeFromFile(ctx, spec, pin)
		if err == nil {
			return pinOr(got), nodeLine(got, "from .nvmrc "+spec), nil
		}
		if !errors.Is(err, errUnknownSpec) {
			return "", fmt.Sprintf("Node.js %s (server default; could not resolve .nvmrc %s: %v)", NodePin, spec, err), nil
		}
	}
	if spec := strings.TrimSpace(h.NodeEngines); spec != "" {
		rng, err := ParseRange(spec)
		if err != nil {
			return "", fmt.Sprintf("Node.js %s (server default; engines.node %q is not understood)", NodePin, spec), nil
		}
		if rng.Contains(pin) {
			return "", fmt.Sprintf("Node.js %s (server default, meets engines.node %s)", NodePin, spec), nil
		}
		rels, err := r.nodeReleases(ctx)
		if err != nil {
			return "", fmt.Sprintf("Node.js %s (server default; could not list Node.js releases: %v)", NodePin, err), nil
		}
		for _, rel := range rels {
			if rng.Contains(rel.Version) {
				return rel.Version.String(), fmt.Sprintf("Node.js %s (from engines.node %s)", rel.Version, spec), nil
			}
		}
		return "", fmt.Sprintf("Node.js %s (server default; no release matches engines.node %s)", NodePin, spec), nil
	}
	return "", "Node.js " + NodePin + " (server default)", nil
}

// pinOr is the version to install: empty when it is the pinned one.
func pinOr(v Version) string {
	if v == mustVersion(NodePin) {
		return ""
	}
	return v.String()
}

func nodeLine(v Version, why string) string {
	if v == mustVersion(NodePin) {
		return "Node.js " + NodePin + " (server default, " + why + ")"
	}
	return "Node.js " + v.String() + " (" + why + ")"
}

var errUnknownSpec = errors.New("not a version")

// nodeFromFile understands what nvm accepts in .nvmrc: a version or part of
// one, "lts/*", "lts/<codename>" and "node"/"latest"/"stable"/"current".
func (r *Resolver) nodeFromFile(ctx context.Context, spec string, pin Version) (Version, error) {
	s := strings.ToLower(strings.TrimSpace(spec))
	switch {
	case s == "node" || s == "latest" || s == "stable" || s == "current":
		rels, err := r.nodeReleases(ctx)
		if err != nil {
			return Version{}, err
		}
		return rels[0].Version, nil
	case strings.HasPrefix(s, "lts/"):
		name := strings.TrimPrefix(s, "lts/")
		rels, err := r.nodeReleases(ctx)
		if err != nil {
			return Version{}, err
		}
		for _, rel := range rels {
			if rel.LTS != "" && (name == "*" || strings.EqualFold(rel.LTS, name)) {
				return rel.Version, nil
			}
		}
		return Version{}, fmt.Errorf("no LTS release named %s", name)
	}
	s = strings.TrimPrefix(s, "v")
	if !nodeVersionRe.MatchString(s) {
		return Version{}, errUnknownSpec
	}
	return r.nodeMatching(ctx, s, pin)
}

// nodeMatching resolves "18", "18.20" or "18.20.4". A partial version that
// the pinned Node.js matches keeps the pinned one.
func (r *Resolver) nodeMatching(ctx context.Context, s string, pin Version) (Version, error) {
	p, err := parsePartial(s)
	if err != nil || p.parts == 0 {
		return Version{}, errUnknownSpec
	}
	if p.parts == 3 {
		return p.v, nil
	}
	if matches(p, pin) {
		return pin, nil
	}
	rels, err := r.nodeReleases(ctx)
	if err != nil {
		return Version{}, err
	}
	for _, rel := range rels {
		if matches(p, rel.Version) {
			return rel.Version, nil
		}
	}
	return Version{}, fmt.Errorf("no Node.js release matches %s", s)
}

func matches(p partial, v Version) bool {
	for i := 0; i < p.parts; i++ {
		if p.v[i] != v[i] {
			return false
		}
	}
	return true
}

// nodeReleases lists releases for this host, newest first.
func (r *Resolver) nodeReleases(ctx context.Context) ([]NodeRelease, error) {
	var rels []NodeRelease
	var err error
	if r.NodeIndex != nil {
		rels, err = r.NodeIndex(ctx)
	} else {
		rels, err = r.cachedIndex(ctx)
	}
	if err != nil {
		return nil, err
	}
	if len(rels) == 0 {
		return nil, errors.New("no Node.js releases listed")
	}
	sorted := append([]NodeRelease(nil), rels...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Version.Compare(sorted[j].Version) > 0 })
	return sorted, nil
}

const nodeIndexURL = "https://nodejs.org/dist/index.json"

func (r *Resolver) cachedIndex(ctx context.Context) ([]NodeRelease, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cached != nil && time.Since(r.fetched) < time.Hour {
		return r.cached, nil
	}
	rels, err := fetchNodeIndex(ctx, http.DefaultClient, nodeIndexURL, nodeFile())
	if err != nil {
		return nil, err
	}
	r.cached, r.fetched = rels, time.Now()
	return rels, nil
}

// nodeFile is the index.json "files" entry of the tarball this host needs.
func nodeFile() string {
	if runtime.GOARCH == "arm64" {
		return "linux-arm64"
	}
	return "linux-x64"
}

func fetchNodeIndex(ctx context.Context, client *http.Client, url, file string) ([]NodeRelease, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return parseNodeIndex(io.LimitReader(resp.Body, 16<<20), file)
}

func parseNodeIndex(r io.Reader, file string) ([]NodeRelease, error) {
	var raw []struct {
		Version string          `json:"version"`
		LTS     json.RawMessage `json:"lts"`
		Files   []string        `json:"files"`
	}
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return nil, fmt.Errorf("read Node.js release list: %w", err)
	}
	var out []NodeRelease
	for _, e := range raw {
		p, err := parsePartial(e.Version)
		if err != nil || p.parts != 3 || strings.ContainsAny(e.Version, "-+") {
			continue
		}
		has := false
		for _, f := range e.Files {
			if f == file {
				has = true
				break
			}
		}
		if !has {
			continue
		}
		var lts string
		_ = json.Unmarshal(e.LTS, &lts) // false for non-LTS releases
		out = append(out, NodeRelease{Version: p.v, LTS: lts})
	}
	return out, nil
}
