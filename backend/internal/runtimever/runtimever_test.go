package runtimever

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func TestRange(t *testing.T) {
	cases := []struct {
		rng string
		in  []string
		out []string
	}{
		{">=18", []string{"18.0.0", "20.18.1", "22.1.0"}, []string{"16.20.2", "17.9.9"}},
		{">=18 <21", []string{"18.0.0", "20.18.1"}, []string{"21.0.0", "16.0.0"}},
		{"^18.17.0", []string{"18.17.0", "18.20.4"}, []string{"18.16.9", "19.0.0", "20.18.1"}},
		{"18.x", []string{"18.0.0", "18.20.4"}, []string{"20.18.1"}},
		{"18", []string{"18.20.4"}, []string{"20.18.1"}},
		{"~18.2", []string{"18.2.0", "18.2.9"}, []string{"18.3.0"}},
		{"16 || 18", []string{"16.1.0", "18.2.0"}, []string{"20.18.1"}},
		{"16 - 18", []string{"16.0.0", "18.99.0"}, []string{"19.0.0"}},
		{"*", []string{"20.18.1"}, nil},
		{">= 22.0.0", []string{"22.0.0"}, []string{"20.18.1"}},
		{"<=20", []string{"20.99.0"}, []string{"21.0.0"}},
		{">20", []string{"21.0.0"}, []string{"20.99.0"}},
		{"=20.18.1", []string{"20.18.1"}, []string{"20.18.2"}},
		{"^0.2.3", []string{"0.2.9"}, []string{"0.3.0"}},
	}
	for _, c := range cases {
		r, err := ParseRange(c.rng)
		if err != nil {
			t.Fatalf("%q: %v", c.rng, err)
		}
		for _, v := range c.in {
			if !r.Contains(mustVersion(v)) {
				t.Errorf("%q should contain %s", c.rng, v)
			}
		}
		for _, v := range c.out {
			if r.Contains(mustVersion(v)) {
				t.Errorf("%q should not contain %s", c.rng, v)
			}
		}
	}
	for _, bad := range []string{"", "abc", "1.2.3.4", ">=lts"} {
		if _, err := ParseRange(bad); err == nil {
			t.Errorf("%q should not parse", bad)
		}
	}
}

func fakeIndex(calls *int) func(context.Context) ([]NodeRelease, error) {
	return func(context.Context) ([]NodeRelease, error) {
		*calls++
		return []NodeRelease{
			{Version: mustVersion("18.20.4"), LTS: "Hydrogen"},
			{Version: mustVersion("23.4.0")},
			{Version: mustVersion("22.12.0"), LTS: "Jod"},
			{Version: mustVersion("20.18.1"), LTS: "Iron"},
			{Version: mustVersion("20.19.0"), LTS: "Iron"},
			{Version: mustVersion("16.20.2"), LTS: "Gallium"},
		}, nil
	}
}

func TestResolveKeepsPinsForProjectsThatAskForNothing(t *testing.T) {
	calls := 0
	r := &Resolver{NodeIndex: fakeIndex(&calls)}
	ctx := context.Background()
	for _, preset := range []models.RuntimePreset{models.PresetGoBinary, models.PresetReactStatic, models.PresetNextJSNode, models.PresetLaravel, models.PresetWordPress} {
		c, log, err := r.Resolve(ctx, preset, "web/dist", Settings{}, Hints{PackageJSON: true})
		if err != nil {
			t.Fatal(err)
		}
		if c != (Choice{}) {
			t.Fatalf("%s: expected pinned toolchains, got %+v", preset, c)
		}
		if len(log) == 0 || !strings.Contains(strings.Join(log, "\n"), "server default") {
			t.Fatalf("%s: log %q", preset, log)
		}
	}
	if calls != 0 {
		t.Fatalf("no release list is needed when nothing is asked for, fetched %d times", calls)
	}
}

func TestResolveGo(t *testing.T) {
	r := &Resolver{}
	ctx := context.Background()
	cases := []struct {
		s    Settings
		h    Hints
		want string
	}{
		{Settings{}, Hints{Go: "1.22"}, ""},
		{Settings{}, Hints{Go: "1.22", GoToolchain: "1.22.3"}, ""},
		{Settings{}, Hints{Go: "1.27.5"}, ""},
		{Settings{}, Hints{Go: "1.28"}, "1.28.0"},
		{Settings{}, Hints{Go: "1.28", GoToolchain: "1.28.2"}, "1.28.2"},
		{Settings{}, Hints{Go: "1.29rc1"}, ""},
		{Settings{Go: "1.22.3"}, Hints{Go: "1.28"}, "1.22.3"},
		{Settings{Go: "go1.23"}, Hints{}, "1.23.0"},
		{Settings{Go: "1.20"}, Hints{}, "1.20"},
		{Settings{Go: "1.27.5"}, Hints{}, ""},
	}
	for _, c := range cases {
		got, _, err := r.Resolve(ctx, models.PresetGoBinary, "", c.s, c.h)
		if err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
		if got.Go != c.want || got.Node != "" {
			t.Errorf("%+v %+v: got %+v, want Go %q", c.s, c.h, got, c.want)
		}
	}
	if _, _, err := r.Resolve(ctx, models.PresetGoBinary, "", Settings{Go: "latest"}, Hints{}); err == nil {
		t.Fatal("an invalid Go setting must fail")
	}
}

func TestResolveNode(t *testing.T) {
	calls := 0
	r := &Resolver{NodeIndex: fakeIndex(&calls)}
	ctx := context.Background()
	cases := []struct {
		s    Settings
		h    Hints
		want string
	}{
		{Settings{}, Hints{NodeFile: "20"}, ""},
		{Settings{}, Hints{NodeFile: "v18"}, "18.20.4"},
		{Settings{}, Hints{NodeFile: "18.19.0"}, "18.19.0"},
		{Settings{}, Hints{NodeFile: "20.18.1"}, ""},
		{Settings{}, Hints{NodeFile: "lts/*"}, "22.12.0"},
		{Settings{}, Hints{NodeFile: "lts/hydrogen"}, "18.20.4"},
		{Settings{}, Hints{NodeFile: "node"}, "23.4.0"},
		{Settings{}, Hints{NodeEngines: ">=18"}, ""},
		{Settings{}, Hints{NodeEngines: "^22"}, "22.12.0"},
		{Settings{}, Hints{NodeEngines: "18.x"}, "18.20.4"},
		{Settings{}, Hints{NodeEngines: ">=99"}, ""},
		{Settings{}, Hints{NodeEngines: "nonsense"}, ""},
		{Settings{}, Hints{NodeFile: "18", NodeEngines: ">=22"}, "18.20.4"},
		{Settings{}, Hints{NodeFile: "# just a comment", NodeEngines: "^22"}, "22.12.0"},
		{Settings{Node: "22"}, Hints{NodeFile: "18"}, "22.12.0"},
		{Settings{Node: "18.20.1"}, Hints{}, "18.20.1"},
		{Settings{Node: "20"}, Hints{}, ""},
	}
	for _, c := range cases {
		got, log, err := r.Resolve(ctx, models.PresetReactStatic, "", c.s, c.h)
		if err != nil {
			t.Fatalf("%+v %+v: %v", c.s, c.h, err)
		}
		if got.Node != c.want {
			t.Errorf("%+v %+v: got %q, want %q (%v)", c.s, c.h, got.Node, c.want, log)
		}
	}
	if _, _, err := r.Resolve(ctx, models.PresetReactStatic, "", Settings{Node: "19"}, Hints{}); err == nil {
		t.Fatal("a setting that matches no release must fail")
	}
	if _, _, err := r.Resolve(ctx, models.PresetReactStatic, "", Settings{Node: "14"}, Hints{}); err == nil {
		t.Fatal("Node.js older than 16 must be refused")
	}
}

func TestResolveNodeFallsBackWhenOffline(t *testing.T) {
	r := &Resolver{NodeIndex: func(context.Context) ([]NodeRelease, error) { return nil, errors.New("offline") }}
	got, log, err := r.Resolve(context.Background(), models.PresetNextJSNode, "", Settings{}, Hints{NodeEngines: "^22"})
	if err != nil || got.Node != "" || !strings.Contains(log[0], "could not list") {
		t.Fatalf("got %+v %v %v", got, log, err)
	}
	// An exact version needs no list.
	got, _, err = r.Resolve(context.Background(), models.PresetNextJSNode, "", Settings{}, Hints{NodeFile: "18.20.4"})
	if err != nil || got.Node != "18.20.4" {
		t.Fatalf("got %+v %v", got, err)
	}
	// A setting made in the dashboard must not be silently ignored.
	if _, _, err := r.Resolve(context.Background(), models.PresetNextJSNode, "", Settings{Node: "22"}, Hints{}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestResolvePHPAndNeeds(t *testing.T) {
	r := &Resolver{}
	got, log, err := r.Resolve(context.Background(), models.PresetLaravel, "", Settings{PHP: "1.4.0", Node: "18.20.4"}, Hints{})
	if err != nil {
		t.Fatal(err)
	}
	if got.PHP != "1.4.0" || got.Node != "" || len(log) != 1 {
		t.Fatalf("laravel without package.json: %+v %v", got, log)
	}
	got, _, _ = r.Resolve(context.Background(), models.PresetLaravel, "", Settings{PHP: "1.13.1", Node: "18.20.4"}, Hints{PackageJSON: true})
	if got.PHP != "" || got.Node != "18.20.4" {
		t.Fatalf("laravel with package.json: %+v", got)
	}
	got, _, _ = r.Resolve(context.Background(), models.PresetGoBinary, "", Settings{Node: "18.20.4", PHP: "1.4.0"}, Hints{})
	if got.Node != "" || got.PHP != "" {
		t.Fatalf("go-binary without frontend uses no Node or PHP: %+v", got)
	}
	if _, err := NormalizePHP("8.3"); err == nil {
		t.Fatal("a PHP version is not a FrankenPHP release")
	}
}

func TestParseHints(t *testing.T) {
	h := ParseHints("go=1.28\ngo_toolchain=1.28.2\npackage_json=1\nnode_file=v18\nnode_engines=>=18 <21\n")
	if h != (Hints{Go: "1.28", GoToolchain: "1.28.2", PackageJSON: true, NodeFile: "v18", NodeEngines: ">=18 <21"}) {
		t.Fatalf("%+v", h)
	}
}

func TestParseNodeIndex(t *testing.T) {
	in := `[{"version":"v22.12.0","lts":"Jod","files":["linux-x64","win-x64-msi"]},
	{"version":"v23.4.0","lts":false,"files":["linux-x64"]},
	{"version":"v0.10.0","lts":false,"files":["src"]},
	{"version":"v20.18.1","lts":"Iron","files":["linux-arm64"]}]`
	rels, err := parseNodeIndex(strings.NewReader(in), "linux-x64")
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 2 || rels[0].LTS != "Jod" || rels[1].LTS != "" || rels[1].Version != mustVersion("23.4.0") {
		t.Fatalf("%+v", rels)
	}
}

// The pins here must match the toolchain helper's.
func TestPinsMatchToolchainHelper(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "arvedeploy-toolchain"))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"GO_VERSION_PIN": GoPin, "NODE_VERSION_PIN": NodePin, "FRANKENPHP_VERSION_PIN": FrankenPHPPin} {
		m := regexp.MustCompile(key + `="([^"]+)"`).FindSubmatch(b)
		if m == nil || string(m[1]) != want {
			t.Errorf("%s: helper %q, runtimever %q", key, m, want)
		}
	}
}

func TestPinsMatchDashboard(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "dashboard", "src", "BuildSettings.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"GO_PIN": GoPin, "NODE_PIN": NodePin, "PHP_PIN": FrankenPHPPin} {
		m := regexp.MustCompile(`const ` + key + ` = '([^']+)'`).FindSubmatch(b)
		if m == nil || string(m[1]) != want {
			t.Errorf("%s: dashboard %q, runtimever %q", key, m, want)
		}
	}
}
