package cloudflare

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	testToken  = "cfut_0123456789abcdefghijklmnopqrstuvwxyz"
	testSecret = "c2VjcmV0LXR1bm5lbA=="
	host       = "panel.example.com"
)

// fakeAPI imitates the parts of Cloudflare used here: the tunnel's list is
// replaced as a whole, and an application may only use a policy that exists.
type fakeAPI struct {
	t        *testing.T
	config   map[string]any
	source   string
	apps     map[string]map[string]any
	policies map[string]map[string]any
	dns      map[string]map[string]any
	fail     string // "METHOD path-prefix" answered with 403
	writes   []string
	next     int
}

func newFake(t *testing.T) *fakeAPI {
	f := &fakeAPI{t: t, source: "cloudflare", apps: map[string]map[string]any{}, policies: map[string]map[string]any{}, dns: map[string]map[string]any{}}
	must(t, json.Unmarshal([]byte(`{
		"warp-routing": {"enabled": true},
		"originRequest": {"connectTimeout": 30},
		"ingress": [
			{"hostname": "guard.example.com", "service": "http://localhost:7000", "originRequest": {"noTLSVerify": true, "unknownKey": [1, 2]}},
			{"hostname": "terminal.example.com", "service": "http://localhost:7001"},
			{"hostname": "*.example.com", "service": "http://localhost:80"},
			{"service": "http_status:404"}
		]}`), &f.config))
	f.apps["guard"] = map[string]any{"id": "guard", "name": "guard", "type": "self_hosted", "domain": "guard.example.com",
		"policies": []any{map[string]any{"decision": "allow", "include": []any{map[string]any{"email": map[string]any{"email": "me@example.com"}}}}}}
	f.dns["guard"] = map[string]any{"id": "guard", "type": "CNAME", "name": "guard.example.com", "content": "tun1.cfargotunnel.com", "proxied": true}
	return f
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := func(status int, result any) {
		w.WriteHeader(status)
		body := map[string]any{"success": status == 200, "result": result, "errors": []any{}, "result_info": map[string]any{"total_pages": 1}}
		if status != 200 {
			body["errors"] = []any{map[string]any{"code": 10000, "message": "refused"}}
		}
		_ = json.NewEncoder(w).Encode(body)
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		answer(401, nil)
		return
	}
	if f.fail != "" && strings.HasPrefix(r.Method+" "+r.URL.Path, f.fail) {
		answer(403, nil)
		return
	}
	var body map[string]any
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+r.URL.Path)
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	add := func(into map[string]map[string]any) {
		f.next++
		id := fmt.Sprintf("id%d", f.next)
		body["id"] = id
		into[id] = body
		answer(200, body)
	}
	one := func(from map[string]map[string]any, id string) {
		got, ok := from[id]
		if !ok {
			answer(404, nil)
			return
		}
		if r.Method == http.MethodDelete {
			delete(from, id)
		}
		answer(200, got)
	}
	list := func(from map[string]map[string]any, keep func(map[string]any) bool) {
		out := []any{}
		for _, v := range from {
			if keep(v) {
				out = append(out, v)
			}
		}
		answer(200, out)
	}
	path := r.URL.Path
	switch {
	case path == "/zones":
		out := []any{}
		if r.URL.Query().Get("name") == "example.com" {
			out = append(out, map[string]any{"id": "zone1", "name": "example.com", "account": map[string]any{"id": "acc1"}})
		}
		answer(200, out)
	case path == "/accounts/acc1/cfd_tunnel/tun1":
		answer(200, map[string]any{"id": "tun1", "name": "vps"})
	case path == "/accounts/acc1/cfd_tunnel/tun1/configurations":
		if r.Method == http.MethodPut {
			f.config = body["config"].(map[string]any)
			rules := f.config["ingress"].([]any)
			if last := rules[len(rules)-1].(map[string]any); last["hostname"] != nil {
				f.t.Error("the tunnel's list must end with a catch-all")
			}
		}
		answer(200, map[string]any{"source": f.source, "config": f.config})
	case path == "/accounts/acc1/access/policies":
		add(f.policies)
	case strings.HasPrefix(path, "/accounts/acc1/access/policies/"):
		id := filepath.Base(path)
		for _, app := range f.apps {
			if strings.Contains(fmt.Sprint(app["policies"]), "id:"+id) {
				answer(409, nil)
				return
			}
		}
		one(f.policies, id)
	case path == "/accounts/acc1/access/apps" && r.Method == http.MethodGet:
		list(f.apps, func(map[string]any) bool { return true })
	case path == "/accounts/acc1/access/apps":
		for i, p := range body["policies"].([]any) {
			policy, ok := f.policies[p.(map[string]any)["id"].(string)]
			if !ok {
				f.t.Error("application with an unknown policy")
			}
			body["policies"].([]any)[i] = policy
		}
		add(f.apps)
	case strings.HasPrefix(path, "/accounts/acc1/access/apps/"):
		one(f.apps, filepath.Base(path))
	case path == "/zones/zone1/dns_records" && r.Method == http.MethodGet:
		list(f.dns, func(v map[string]any) bool { return v["name"] == r.URL.Query().Get("name") })
	case path == "/zones/zone1/dns_records":
		add(f.dns)
	case strings.HasPrefix(path, "/zones/zone1/dns_records/"):
		one(f.dns, filepath.Base(path))
	default:
		f.t.Errorf("unexpected %s %s", r.Method, path)
		answer(404, nil)
	}
}

func (f *fakeAPI) snapshot() string {
	raw, _ := json.Marshal([]any{f.config, f.apps, f.policies, f.dns})
	return string(raw)
}

func (f *fakeAPI) hosts() (out []string) {
	for _, r := range f.config["ingress"].([]any) {
		out = append(out, fmt.Sprint(r.(map[string]any)["hostname"], "=", r.(map[string]any)["service"]))
	}
	return out
}

type setup struct {
	t      *testing.T
	fake   *fakeAPI
	client *Client
	path   string
	proc   string
	out    bytes.Buffer
	asked  []string
	answer map[string]string
}

func start(t *testing.T) *setup {
	s := &setup{t: t, fake: newFake(t), path: filepath.Join(t.TempDir(), "cloudflare.json"), proc: t.TempDir(), answer: map[string]string{"Lanjut?": "y", "Hapus": "y"}}
	server := httptest.NewServer(s.fake)
	t.Cleanup(server.Close)
	var err error
	s.client, err = NewClient(server.URL, " "+testToken+"\n")
	must(t, err)
	token := base64.StdEncoding.EncodeToString([]byte(`{"a":"acc1","t":"tun1","s":"` + testSecret + `"}`))
	s.process("12", "/usr/bin/cloudflared\x00--no-autoupdate\x00tunnel\x00run\x00--token\x00"+token+"\x00", "")
	s.process("13", "/usr/sbin/nginx\x00", "")
	return s
}

func (s *setup) process(pid, cmdline, environ string) {
	dir := filepath.Join(s.proc, pid)
	must(s.t, os.MkdirAll(dir, 0o755))
	must(s.t, os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmdline), 0o600))
	must(s.t, os.WriteFile(filepath.Join(dir, "environ"), []byte(environ), 0o600))
}

func (s *setup) options() Options {
	return Options{Host: host, Port: 8090, Open: []string{"api/v1/webhooks/*", "api/v1/ci/*"}, Proc: s.proc, Out: &s.out,
		Ask: func(prompt string) (string, error) {
			s.asked = append(s.asked, prompt)
			for start, answer := range s.answer {
				if strings.HasPrefix(prompt, start) {
					return answer, nil
				}
			}
			return "", nil
		}}
}

func (s *setup) state() *State {
	state, err := LoadState(s.path)
	must(s.t, err)
	return state
}

func (s *setup) add() error    { return Add(context.Background(), s.client, s.state(), s.options()) }
func (s *setup) remove() error { return Remove(context.Background(), s.client, s.state(), s.options()) }

func (s *setup) refuses(err error, text string) {
	s.t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		s.t.Fatalf("got %v, want %q", err, text)
	}
}

func TestAddAndRemoveLeaveEverythingElseAlone(t *testing.T) {
	s := start(t)
	before := s.fake.snapshot()
	must(t, s.add())
	want := []string{"guard.example.com=http://localhost:7000", "terminal.example.com=http://localhost:7001",
		host + "=http://127.0.0.1:8090", "*.example.com=http://localhost:80", "<nil>=http_status:404"}
	if got := s.fake.hosts(); !reflect.DeepEqual(got, want) {
		t.Fatalf("tunnel: %v", got)
	}
	if w := s.fake.writes; !strings.Contains(w[len(w)-1], "dns_records") || !strings.HasSuffix(w[0], "/access/policies") {
		t.Fatalf("the login must come first and the address last: %v", w)
	}
	all := s.fake.snapshot()
	for _, part := range []string{`"noTLSVerify":true`, `"unknownKey":[1,2]`, `"warp-routing":{"enabled":true}`, `"connectTimeout":30`,
		`"uri":"panel.example.com/api/v1/ci/*"`, `"content":"tun1.cfargotunnel.com"`, `"email":"me@example.com"`} {
		if !strings.Contains(all, part) {
			t.Errorf("missing %s", part)
		}
	}
	// The address already used for guard.example.com is offered.
	if !strings.Contains(strings.Join(s.asked, "|"), "[me@example.com]") {
		t.Errorf("asked: %v", s.asked)
	}

	writes := len(s.fake.writes)
	must(t, s.add())
	if len(s.fake.writes) != writes {
		t.Error("the second run changed something")
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(s.path), "*", "*"))
	for _, path := range append(files, s.path) {
		raw, _ := os.ReadFile(path)
		if bytes.Contains(raw, []byte(testToken)) || bytes.Contains(raw, []byte(testSecret)) {
			t.Errorf("a secret is in %s", path)
		}
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v", path, info.Mode())
		}
	}
	if len(files) != 1 || strings.Contains(s.out.String(), testToken) || strings.Contains(s.out.String(), testSecret) {
		t.Errorf("backups %v, output %s", files, s.out.String())
	}

	must(t, s.remove())
	if got := s.fake.snapshot(); got != before {
		t.Errorf("not back to the start:\n%s\n%s", before, got)
	}
	s.refuses(s.remove(), "tidak dibuat oleh ARVEDEPLOY")
}

func TestExistingPartsAreUsedAndKept(t *testing.T) {
	s := start(t)
	s.fake.apps["mine"] = map[string]any{"id": "mine", "name": "mine", "domain": host,
		"policies": []any{map[string]any{"decision": "allow", "include": []any{map[string]any{"email": map[string]any{"email": "me@example.com"}}}}}}
	s.fake.dns["mine"] = map[string]any{"id": "mine", "type": "CNAME", "name": host, "content": "tun1.cfargotunnel.com", "proxied": true}
	before := s.fake.snapshot()
	must(t, s.add())
	if len(s.fake.apps) != 3 || len(s.fake.dns) != 2 {
		t.Error("made what was already there")
	}
	must(t, s.remove())
	if s.fake.snapshot() != before {
		t.Error("removed what somebody else made")
	}
}

func TestRefusesBeforeChangingAnything(t *testing.T) {
	policy := func(decision, who string) []any {
		return []any{map[string]any{"decision": decision, "include": []any{map[string]any{who: map[string]any{}}}}}
	}
	for name, c := range map[string]struct {
		change func(*setup)
		want   string
	}{
		"dns in use": {func(s *setup) {
			s.fake.dns["a"] = map[string]any{"id": "a", "type": "A", "name": host, "content": "1.2.3.4", "proxied": true}
		}, "sudah dipakai"},
		"dns of another tunnel": {func(s *setup) {
			s.fake.dns["a"] = map[string]any{"id": "a", "type": "CNAME", "name": host, "content": "tun2.cfargotunnel.com", "proxied": true}
		}, "sudah dipakai"},
		"host in use": {func(s *setup) {
			s.fake.config["ingress"] = append([]any{map[string]any{"hostname": host, "service": "http://localhost:3000"}}, s.fake.config["ingress"].([]any)...)
		}, "sudah mengarah ke http://localhost:3000"},
		"open app": {func(s *setup) {
			s.fake.apps["o"] = map[string]any{"name": "o", "domain": host, "policies": policy("bypass", "everyone")}
		}, "siapa saja"},
		"everyone app": {func(s *setup) {
			s.fake.apps["o"] = map[string]any{"name": "o", "domain": host + "/*", "policies": policy("allow", "everyone")}
		}, "siapa saja"},
		"closed path": {func(s *setup) {
			s.fake.apps["o"] = map[string]any{"name": "o", "domain": host + "/api/v1/ci/*", "policies": policy("allow", "email")}
		}, "bukan Bypass"},
		"local tunnel":  {func(s *setup) { s.fake.source = "local" }, "config.yml"},
		"no token":      {func(s *setup) { s.process("12", "cloudflared\x00tunnel\x00run\x00vps\x00", "") }, "config.yml"},
		"no tunnel":     {func(s *setup) { s.process("12", "sleep\x00", "") }, "belum berjalan"},
		"no permission": {func(s *setup) { s.fake.fail = "GET /accounts/acc1/access" }, "Access: Apps and Policies"},
		"other account": {func(s *setup) {
			s.process("12", "cloudflared\x00tunnel\x00run\x00", "A=b\x00TUNNEL_TOKEN="+base64.StdEncoding.EncodeToString([]byte(`{"a":"acc2","t":"tun1"}`))+"\x00")
		}, "akun Cloudflare lain"},
		"said no":   {func(s *setup) { s.answer["Lanjut?"] = "" }, "dibatalkan"},
		"bad email": {func(s *setup) { s.answer["Email"] = "nobody" }, "bukan alamat email"},
	} {
		t.Run(name, func(t *testing.T) {
			s := start(t)
			c.change(s)
			s.refuses(s.add(), c.want)
			if len(s.fake.writes) != 0 || len(s.state().Hosts) != 0 {
				t.Errorf("changed something: %v", s.fake.writes)
			}
		})
	}
}

func TestContinuesWhereItStopped(t *testing.T) {
	for _, fail := range []string{"POST /accounts/acc1/access/policies", "POST /accounts/acc1/access/apps", "PUT /accounts/acc1/cfd_tunnel", "POST /zones/zone1/dns_records"} {
		t.Run(fail, func(t *testing.T) {
			s := start(t)
			before := s.fake.snapshot()
			s.fake.fail = fail
			s.refuses(s.add(), "menolak token")
			if _, reachable := s.fake.dns["id5"]; reachable {
				t.Error("the address exists already")
			}
			s.fake.fail = ""
			must(t, s.add())
			if len(s.fake.apps) != 3 || len(s.fake.policies) != 2 || len(s.fake.dns) != 2 || len(s.fake.hosts()) != 5 {
				t.Errorf("something is there twice: %s", s.fake.snapshot())
			}
			must(t, s.remove())
			if s.fake.snapshot() != before {
				t.Error("something is left over")
			}
		})
	}
}

func TestRemoveLeavesWhatWasChanged(t *testing.T) {
	s := start(t)
	must(t, s.add())
	for _, r := range s.fake.dns {
		if r["name"] == host {
			r["type"], r["content"] = "A", "1.2.3.4"
		}
	}
	for _, r := range s.fake.config["ingress"].([]any) {
		if r.(map[string]any)["hostname"] == host {
			r.(map[string]any)["service"] = "http://localhost:9999"
		}
	}
	must(t, s.remove())
	if len(s.fake.dns) != 2 || len(s.fake.hosts()) != 5 || len(s.fake.apps) != 1 {
		t.Errorf("%s", s.fake.snapshot())
	}
	if strings.Count(s.out.String(), "Dibiarkan") != 2 {
		t.Error(s.out.String())
	}
}

func TestEmptyTunnelAndNewPort(t *testing.T) {
	s := start(t)
	s.fake.config = nil
	must(t, s.add())
	if got := s.fake.hosts(); !reflect.DeepEqual(got, []string{host + "=http://127.0.0.1:8090", "<nil>=http_status:404"}) {
		t.Fatal(got)
	}
	o := s.options()
	o.Port = 8123
	must(t, Add(context.Background(), s.client, s.state(), o))
	if got := s.fake.hosts(); len(got) != 2 || got[0] != host+"=http://127.0.0.1:8123" {
		t.Fatal(got)
	}
}

func TestTokenFile(t *testing.T) {
	s := start(t)
	token := base64.StdEncoding.EncodeToString([]byte(`{"a":"acc9","t":"tun9"}`))
	s.process("12", "cloudflared\x00tunnel\x00run\x00--token-file=/etc/t\x00", "")
	must(t, os.MkdirAll(filepath.Join(s.proc, "12", "root", "etc"), 0o755))
	must(t, os.WriteFile(filepath.Join(s.proc, "12", "root", "etc", "t"), []byte(token+"\n"), 0o600))
	if got, _ := LocalTunnels(s.proc); !reflect.DeepEqual(got, []Tunnel{{"acc9", "tun9"}}) {
		t.Fatal(got)
	}
}

func TestNotAToken(t *testing.T) {
	for _, token := range []string{"", "short", strings.Repeat("a b", 20), testToken + "\r\nX: y"} {
		if _, err := NewClient("", token); err == nil {
			t.Errorf("%q was accepted", token)
		}
	}
}
