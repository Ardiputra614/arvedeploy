package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Made is what was created here for one hostname. An empty field means the
// thing was there before, or was never needed, and is not ours to delete.
type Made struct {
	Account string `json:"account"`
	Tunnel  string `json:"tunnel"`
	Zone    string `json:"zone"`

	Service      string `json:"service,omitempty"` // the tunnel's rule
	Record       string `json:"dns_record,omitempty"`
	App          string `json:"access_app,omitempty"`
	Policy       string `json:"access_policy,omitempty"`
	BypassApp    string `json:"bypass_app,omitempty"`
	BypassPolicy string `json:"bypass_policy,omitempty"`
}

func (m *Made) empty() bool {
	return m.Service == "" && m.Record == "" && m.App == "" && m.Policy == "" && m.BypassApp == "" && m.BypassPolicy == ""
}

// State is a small file that never holds the token.
type State struct {
	path  string
	Hosts map[string]*Made `json:"hosts"`
}

func LoadState(path string) (*State, error) {
	s := &State{path: path, Hosts: map[string]*Made{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if s.Hosts == nil {
		s.Hosts = map[string]*Made{}
	}
	return s, nil
}

func (s *State) save() error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Options is one hostname to put behind Access.
type Options struct {
	Host  string
	Port  int
	Open  []string // paths that skip the login, such as api/v1/webhooks/*
	Email string   // who may log in; asked for when empty
	Yes   bool     // do not ask before changing

	Proc string // /proc
	Out  io.Writer
	Ask  func(prompt string) (string, error)
}

var (
	hostShape = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	pathShape = regexp.MustCompile(`^[A-Za-z0-9_./-]+/\*$`)
)

func tunnelTarget(id string) string { return id + ".cfargotunnel.com" }

func sameService(a, b string) bool {
	norm := func(s string) string {
		return strings.TrimSuffix(strings.Replace(strings.ToLower(s), "//localhost:", "//127.0.0.1:", 1), "/")
	}
	return norm(a) == norm(b)
}

// Add shows what is missing in Cloudflare, asks, and creates it. The login
// comes first, so the new address is never reachable without it. Running it
// again continues where it stopped.
func Add(ctx context.Context, c *Client, state *State, o Options) error {
	if !hostShape.MatchString(o.Host) {
		return fmt.Errorf("%q bukan alamat yang benar", o.Host)
	}
	if o.Port < 1 || o.Port > 65535 {
		return errors.New("port harus 1 sampai 65535")
	}
	for _, p := range o.Open {
		if !pathShape.MatchString(p) || strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
			return fmt.Errorf("%q bukan jalur yang benar", p)
		}
	}
	tunnels, running := LocalTunnels(o.Proc)
	if len(tunnels) == 0 {
		if running {
			return errors.New("tunnel di server ini diatur lewat file di server (config.yml), jadi belum bisa diisi otomatis")
		}
		return errors.New("cloudflared belum berjalan di server ini; pasang dulu dari Zero Trust > Networks > Tunnels")
	}

	z, err := c.findZone(ctx, o.Host)
	if err != nil {
		return err
	}
	tunnel, config, err := pickTunnel(ctx, c, tunnels, o.Host, z)
	if err != nil {
		return err
	}
	apps, err := c.accessApps(ctx, tunnel.Account)
	if err != nil {
		return err
	}
	records, err := c.addressRecords(ctx, z.ID, o.Host)
	if err != nil {
		return err
	}
	made := state.Hosts[o.Host]
	if made == nil {
		made = &Made{}
	}
	if !made.empty() && (made.Tunnel != tunnel.ID || made.Zone != z.ID) {
		return fmt.Errorf("%s dibuat untuk tunnel lain; jalankan dulu: arvedeploy cloudflare remove %s", o.Host, o.Host)
	}
	service := fmt.Sprintf("http://127.0.0.1:%d", o.Port)

	// Everything that is in the way is found before anything is changed.
	needApp, needRule, needRecord := true, true, true
	for i := range apps {
		if apps[i].covers(o.Host) {
			if apps[i].open() {
				return fmt.Errorf("aplikasi Access %q untuk %s membiarkan siapa saja masuk; perbaiki atau hapus dulu di Zero Trust", apps[i].Name, o.Host)
			}
			needApp = false
		}
	}
	var open []string
	for _, p := range o.Open {
		covered := false
		for i := range apps {
			if apps[i].covers(o.Host + "/" + p) {
				if !apps[i].bypassed() {
					return fmt.Errorf("aplikasi Access %q untuk jalur %s sudah ada tetapi bukan Bypass; perbaiki atau hapus dulu di Zero Trust", apps[i].Name, p)
				}
				covered = true
			}
		}
		if !covered {
			open = append(open, p)
		}
	}
	for _, r := range config.rules() {
		if strings.EqualFold(r.Hostname, o.Host) && r.Path == "" {
			switch {
			case sameService(r.Service, service):
				needRule = false
			case made.Service == "" || !sameService(r.Service, made.Service):
				return fmt.Errorf("%s di tunnel sudah mengarah ke %s; hapus dulu di Cloudflare atau pakai nama lain", o.Host, r.Service)
			}
		}
	}
	for _, r := range records {
		if r.Type != "CNAME" || !strings.EqualFold(strings.TrimSuffix(r.Content, "."), tunnelTarget(tunnel.ID)) || !r.Proxied {
			return fmt.Errorf("DNS %s sudah dipakai (%s ke %s); hapus dulu di Cloudflare atau pakai nama lain", o.Host, r.Type, r.Content)
		}
		needRecord = false
	}

	if !needApp && !needRule && !needRecord && len(open) == 0 {
		fmt.Fprintf(o.Out, "%s sudah lengkap di Cloudflare; tidak ada yang diubah.\n", o.Host)
		return nil
	}
	var emails []string
	if needApp {
		if emails, err = whoMayLogIn(o, apps, z.Name); err != nil {
			return err
		}
	}
	name, err := c.tunnelName(ctx, tunnel.Account, tunnel.ID)
	if err != nil {
		return err
	}

	fmt.Fprintf(o.Out, "\nYang akan dibuat di Cloudflare untuk %s:\n", o.Host)
	line := func(need bool, what string) {
		if need {
			fmt.Fprintln(o.Out, "  + "+what)
		} else {
			fmt.Fprintln(o.Out, "  = "+what+" (sudah ada, dipakai)")
		}
	}
	if needApp {
		line(true, "Login   : hanya "+strings.Join(emails, ", "))
	} else {
		line(false, "Login")
	}
	if len(o.Open) > 0 {
		line(len(open) > 0, "Jalur tanpa login: "+strings.Join(o.Open, ", "))
	}
	line(needRule, fmt.Sprintf("Tunnel  : %s ke 127.0.0.1:%d", name, o.Port))
	line(needRecord, "DNS     : "+o.Host)
	if others := otherHosts(config, o.Host); len(others) > 0 {
		fmt.Fprintf(o.Out, "Tidak diubah: %s\n", strings.Join(others, ", "))
	}
	if strings.Count(strings.TrimSuffix(o.Host, "."+z.Name), ".") > 0 {
		fmt.Fprintf(o.Out, "Perhatian: sertifikat gratis Cloudflare hanya untuk satu tingkat (nama.%s).\n", z.Name)
	}
	if !o.Yes {
		answer, err := o.Ask("Lanjut? [y/N]")
		if err != nil {
			return err
		}
		if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "ya") && !strings.EqualFold(answer, "yes") {
			return errors.New("dibatalkan; belum ada yang diubah")
		}
	}

	made.Account, made.Tunnel, made.Zone = tunnel.Account, tunnel.ID, z.ID
	state.Hosts[o.Host] = made
	// Written first: nothing may be created that could not be recorded.
	if err := state.save(); err != nil {
		return err
	}
	if needApp {
		include := []any{}
		for _, email := range emails {
			include = append(include, map[string]any{"email": map[string]string{"email": email}})
		}
		if err := c.addApp(ctx, state, tunnel.Account, o.Host, "allow", include, []string{o.Host}, &made.App, &made.Policy); err != nil {
			return err
		}
	}
	if len(open) > 0 {
		uris := make([]string, len(open))
		for i, p := range open {
			uris[i] = o.Host + "/" + p
		}
		include := []any{map[string]any{"everyone": map[string]any{}}}
		if err := c.addApp(ctx, state, tunnel.Account, o.Host+" (tanpa login)", "bypass", include, uris, &made.BypassApp, &made.BypassPolicy); err != nil {
			return err
		}
	}
	if needRule {
		if err := c.addRule(ctx, state, made, o.Host, service); err != nil {
			return err
		}
	}
	if needRecord {
		if made.Record, err = c.create(ctx, permDNS, dnsPath(z.ID), map[string]any{
			"type": "CNAME", "name": o.Host, "content": tunnelTarget(tunnel.ID), "proxied": true, "ttl": 1, "comment": "ARVEDEPLOY",
		}); err != nil {
			return err
		}
		if err := state.save(); err != nil {
			return err
		}
	}
	fmt.Fprintln(o.Out, "Selesai di Cloudflare.")
	return nil
}

// pickTunnel prefers the tunnel that already serves host, then the one that
// serves the most names of its domain.
func pickTunnel(ctx context.Context, c *Client, tunnels []Tunnel, host string, z *zone) (Tunnel, *tunnelConfig, error) {
	var best Tunnel
	var bestConfig *tunnelConfig
	var lastErr error
	score := -1
	for _, t := range tunnels {
		if z.Account.ID != "" && t.Account != z.Account.ID {
			lastErr = fmt.Errorf("tunnel di server ini milik akun Cloudflare lain dari %s", z.Name)
			continue
		}
		config, err := c.tunnelConfig(ctx, t.Account, t.ID)
		if err != nil {
			lastErr = err
			continue
		}
		if config.source == "local" {
			lastErr = errors.New("tunnel di server ini diatur lewat file di server (config.yml), jadi belum bisa diisi otomatis")
			continue
		}
		n := 0
		for _, r := range config.rules() {
			if strings.EqualFold(r.Hostname, host) {
				n += 1000
			} else if strings.HasSuffix(strings.ToLower(r.Hostname), "."+z.Name) {
				n++
			}
		}
		if n > score {
			best, bestConfig, score = t, config, n
		}
	}
	if bestConfig == nil {
		return best, nil, lastErr
	}
	return best, bestConfig, nil
}

func otherHosts(t *tunnelConfig, host string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range t.rules() {
		if r.Hostname != "" && !strings.EqualFold(r.Hostname, host) && !seen[r.Hostname] {
			seen[r.Hostname] = true
			out = append(out, r.Hostname)
		}
	}
	return out
}

func whoMayLogIn(o Options, apps []accessApp, zoneName string) ([]string, error) {
	answer := o.Email
	if answer == "" {
		// The address already used for another application of this domain.
		count, suggestion := map[string]int{}, ""
		for i := range apps {
			if !strings.Contains(strings.ToLower(apps[i].Domain), zoneName) {
				continue
			}
			for _, email := range apps[i].emails() {
				count[email]++
				if n := count[email] - count[suggestion]; suggestion == "" || n > 0 || n == 0 && email < suggestion {
					suggestion = email
				}
			}
		}
		prompt := "Email yang boleh login"
		if suggestion != "" {
			prompt += " [" + suggestion + "]"
		}
		var err error
		if answer, err = o.Ask(prompt); err != nil {
			return nil, err
		}
		if answer == "" {
			answer = suggestion
		}
	}
	var out []string
	for _, email := range strings.Split(answer, ",") {
		email = strings.TrimSpace(email)
		parsed, err := mail.ParseAddress(email)
		if err != nil || parsed.Address != email {
			return nil, fmt.Errorf("%q bukan alamat email", email)
		}
		out = append(out, email)
	}
	return out, nil
}

func (c *Client) addApp(ctx context.Context, state *State, account, name, decision string, include []any, uris []string, app, policy *string) error {
	// Left over when the application was deleted by hand.
	if *policy != "" {
		_, _ = c.do(ctx, permAccess, http.MethodDelete, accessPath(account)+"/policies/"+url.PathEscape(*policy), nil, nil)
	}
	*app, *policy = "", ""
	var err error
	if *policy, err = c.create(ctx, permAccess, accessPath(account)+"/policies", map[string]any{
		"name": "ARVEDEPLOY " + name, "decision": decision, "include": include,
	}); err != nil {
		return err
	}
	if err := state.save(); err != nil {
		return err
	}
	destinations := []any{}
	for _, uri := range uris {
		destinations = append(destinations, map[string]string{"type": "public", "uri": uri})
	}
	if *app, err = c.create(ctx, permAccess, accessPath(account)+"/apps", map[string]any{
		"name": "ARVEDEPLOY " + name, "type": "self_hosted", "domain": uris[0], "destinations": destinations,
		"policies":         []any{map[string]any{"id": *policy, "precedence": 1}},
		"session_duration": "24h", "app_launcher_visible": decision == "allow", "http_only_cookie_attribute": true,
	}); err != nil {
		return err
	}
	return state.save()
}

// addRule reads the tunnel again right before writing it, because Cloudflare
// replaces the whole list, and checks afterwards that nothing went missing.
func (c *Client) addRule(ctx context.Context, state *State, made *Made, host, service string) error {
	config, err := c.tunnelConfig(ctx, made.Account, made.Tunnel)
	if err != nil {
		return err
	}
	backup, err := state.backup(made.Tunnel, config.raw)
	if err != nil {
		return err
	}
	before := config.rules()
	at, replace := len(before), false
	for i, r := range before {
		if strings.EqualFold(r.Hostname, host) && r.Path == "" {
			if made.Service == "" || !sameService(r.Service, made.Service) {
				return fmt.Errorf("%s baru saja diisi orang lain di tunnel; jalankan lagi", host)
			}
			at, replace = i, true
			break
		}
		// The first match wins, so it goes above every catch-all.
		if at == len(before) && (r.Hostname == "" || strings.HasPrefix(r.Hostname, "*")) {
			at = i
		}
	}
	rule := map[string]json.RawMessage{}
	if replace {
		if err := json.Unmarshal(config.ingress[at], &rule); err != nil {
			return err
		}
	} else {
		rule["hostname"], _ = json.Marshal(host)
	}
	rule["service"], _ = json.Marshal(service)
	raw, err := json.Marshal(rule)
	if err != nil {
		return err
	}
	next := append([]json.RawMessage{}, config.ingress[:at]...)
	next = append(next, raw)
	if replace {
		next = append(next, config.ingress[at+1:]...)
	} else {
		next = append(next, config.ingress[at:]...)
	}
	if at == len(before) {
		next = append(next, json.RawMessage(`{"service":"http_status:404"}`))
	}
	config.ingress = next
	made.Service = service
	if err := state.save(); err != nil {
		return err
	}
	if err := c.putTunnelConfig(ctx, made.Account, made.Tunnel, config); err != nil {
		return err
	}
	return c.verifyRules(ctx, made, before, host, true, backup)
}

func (c *Client) verifyRules(ctx context.Context, made *Made, before []ingressRule, host string, want bool, backup string) error {
	after, err := c.tunnelConfig(ctx, made.Account, made.Tunnel)
	if err != nil {
		return err
	}
	have := map[ingressRule]bool{}
	found := false
	for _, r := range after.rules() {
		have[r] = true
		found = found || strings.EqualFold(r.Hostname, host) && r.Path == ""
	}
	for _, r := range before {
		if (!strings.EqualFold(r.Hostname, host) || r.Path != "") && !have[r] {
			return fmt.Errorf("alamat %s hilang dari tunnel; isi lamanya ada di %s", r.Hostname, backup)
		}
	}
	if found != want {
		return errors.New("tunnel belum berubah di Cloudflare; jalankan lagi")
	}
	return nil
}

func (s *State) backup(tunnel string, raw json.RawMessage) (string, error) {
	dir := filepath.Join(filepath.Dir(s.path), "cloudflare-backup")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, filepath.Base(tunnel)+"-"+time.Now().UTC().Format("20060102-150405")+".json")
	return path, os.WriteFile(path, append(raw, '\n'), 0o600)
}

// Remove deletes what Add created for host and nothing else. What somebody
// changed since then is left alone and named.
func Remove(ctx context.Context, c *Client, state *State, o Options) error {
	made := state.Hosts[o.Host]
	if made == nil {
		return fmt.Errorf("%s tidak dibuat oleh ARVEDEPLOY", o.Host)
	}
	if !o.Yes {
		answer, err := o.Ask("Hapus " + o.Host + " dari Cloudflare (DNS, tunnel, login)? [y/N]")
		if err != nil {
			return err
		}
		if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "ya") && !strings.EqualFold(answer, "yes") {
			return errors.New("dibatalkan; belum ada yang dihapus")
		}
	}
	left := func(what string) {
		fmt.Fprintf(o.Out, "Dibiarkan karena sudah diubah: %s\n", what)
	}
	// The address goes first and the login last.
	if made.Record != "" {
		path := dnsPath(made.Zone) + "/" + url.PathEscape(made.Record)
		var r dnsRecord
		_, err := c.do(ctx, permDNS, http.MethodGet, path, nil, &r)
		switch {
		case isNotFound(err):
		case err != nil:
			return err
		case r.Type != "CNAME" || !strings.EqualFold(r.Name, o.Host) || !strings.EqualFold(r.Content, tunnelTarget(made.Tunnel)):
			left("DNS " + r.Name)
		default:
			if _, err := c.do(ctx, permDNS, http.MethodDelete, path, nil, nil); err != nil && !isNotFound(err) {
				return err
			}
		}
		made.Record = ""
		if err := state.save(); err != nil {
			return err
		}
	}
	if made.Service != "" {
		if err := c.removeRule(ctx, state, made, o.Host, left); err != nil {
			return err
		}
	}
	for _, a := range []struct{ app, policy *string }{{&made.BypassApp, &made.BypassPolicy}, {&made.App, &made.Policy}} {
		if err := c.removeApp(ctx, state, made.Account, o.Host, a.app, a.policy, left); err != nil {
			return err
		}
	}
	delete(state.Hosts, o.Host)
	if err := state.save(); err != nil {
		return err
	}
	fmt.Fprintf(o.Out, "%s sudah dihapus dari Cloudflare.\n", o.Host)
	return nil
}

func (c *Client) removeRule(ctx context.Context, state *State, made *Made, host string, left func(string)) error {
	config, err := c.tunnelConfig(ctx, made.Account, made.Tunnel)
	if err != nil && !isNotFound(err) {
		return err
	}
	if err == nil {
		before := config.rules()
		at := -1
		for i, r := range before {
			if strings.EqualFold(r.Hostname, host) && r.Path == "" {
				if sameService(r.Service, made.Service) {
					at = i
				} else {
					left("alamat " + host + " di tunnel")
				}
				break
			}
		}
		if at >= 0 {
			backup, err := state.backup(made.Tunnel, config.raw)
			if err != nil {
				return err
			}
			config.ingress = append(append([]json.RawMessage{}, config.ingress[:at]...), config.ingress[at+1:]...)
			if err := c.putTunnelConfig(ctx, made.Account, made.Tunnel, config); err != nil {
				return err
			}
			if err := c.verifyRules(ctx, made, before, host, false, backup); err != nil {
				return err
			}
		}
	}
	made.Service = ""
	return state.save()
}

func (c *Client) removeApp(ctx context.Context, state *State, account, host string, app, policy *string, left func(string)) error {
	if *app != "" {
		path := accessPath(account) + "/apps/" + url.PathEscape(*app)
		var a accessApp
		_, err := c.do(ctx, permAccess, http.MethodGet, path, nil, &a)
		switch {
		case isNotFound(err):
		case err != nil:
			return err
		case !strings.EqualFold(strings.SplitN(a.Domain, "/", 2)[0], host):
			left("aplikasi Access " + a.Name)
			*policy = "" // still in use there
		default:
			if _, err := c.do(ctx, permAccess, http.MethodDelete, path, nil, nil); err != nil && !isNotFound(err) {
				return err
			}
		}
		*app = ""
		if err := state.save(); err != nil {
			return err
		}
	}
	if *policy != "" {
		if _, err := c.do(ctx, permAccess, http.MethodDelete, accessPath(account)+"/policies/"+url.PathEscape(*policy), nil, nil); err != nil && !isNotFound(err) {
			left("policy Access ARVEDEPLOY " + host)
		}
		*policy = ""
	}
	return state.save()
}

// Names lists the hostnames that were set up here.
func (s *State) Names() []string {
	out := make([]string, 0, len(s.Hosts))
	for host, made := range s.Hosts {
		if !made.empty() {
			out = append(out, host)
		}
	}
	sort.Strings(out)
	return out
}
