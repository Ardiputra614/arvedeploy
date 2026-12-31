package cloudflare

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Tunnel is one that cloudflared runs on this server.
type Tunnel struct {
	Account string
	ID      string
}

// LocalTunnels reads which tunnels run here from the cloudflared processes. A
// tunnel token names its account and tunnel; the secret in it is not kept.
// running is true when cloudflared runs at all, so that a tunnel configured in
// a file can be told apart from no tunnel.
func LocalTunnels(proc string) (tunnels []Tunnel, running bool) {
	seen := map[Tunnel]bool{}
	pids, _ := filepath.Glob(filepath.Join(proc, "[0-9]*"))
	for _, dir := range pids {
		cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
		if filepath.Base(args[0]) != "cloudflared" {
			continue
		}
		running = true
		token, file := "", ""
		environ, _ := os.ReadFile(filepath.Join(dir, "environ"))
		for _, kv := range bytes.Split(environ, []byte{0}) {
			if v, ok := strings.CutPrefix(string(kv), "TUNNEL_TOKEN="); ok {
				token = v
			}
			if v, ok := strings.CutPrefix(string(kv), "TUNNEL_TOKEN_FILE="); ok {
				file = v
			}
		}
		for i, arg := range args {
			for name, into := range map[string]*string{"--token": &token, "--token-file": &file} {
				if v, ok := strings.CutPrefix(arg, name+"="); ok {
					*into = v
				} else if arg == name && i+1 < len(args) {
					*into = args[i+1]
				}
			}
		}
		if token == "" && file != "" {
			// As the process sees it, which matters inside a container.
			root := "root"
			if !filepath.IsAbs(file) {
				root = "cwd"
			}
			raw, _ := os.ReadFile(filepath.Join(dir, root, file))
			token = string(raw)
		}
		if t, ok := parseTunnelToken(token); ok && !seen[t] {
			seen[t] = true
			tunnels = append(tunnels, t)
		}
	}
	return tunnels, running
}

func parseTunnelToken(token string) (Tunnel, bool) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return Tunnel{}, false
	}
	var t struct {
		Account string `json:"a"`
		Tunnel  string `json:"t"`
	}
	if json.Unmarshal(raw, &t) != nil || t.Account == "" || t.Tunnel == "" {
		return Tunnel{}, false
	}
	return Tunnel{Account: t.Account, ID: t.Tunnel}, true
}

// NotThere is what Lookup answers for a name that does not exist (yet).
const NotThere = "none"

// Lookup asks the domain's own name servers for host. A record made a moment
// ago is there within seconds, while this server's resolver may remember for
// half an hour that the name did not exist. Empty means they could not be
// asked.
func Lookup(ctx context.Context, host string) string {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	_, parent, ok := strings.Cut(host, ".")
	for ok && strings.Contains(parent, ".") {
		// Never ask for host itself here: that is the answer being remembered.
		servers, err := net.DefaultResolver.LookupNS(ctx, parent)
		if err != nil || len(servers) == 0 {
			_, parent, ok = strings.Cut(parent, ".")
			continue
		}
		direct := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 3 * time.Second}
			return d.DialContext(ctx, network, net.JoinHostPort(strings.TrimSuffix(servers[0].Host, "."), "53"))
		}}
		addrs, err := direct.LookupIP(ctx, "ip4", host+".")
		var dnsErr *net.DNSError
		switch {
		case len(addrs) > 0:
			return addrs[0].String()
		case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
			return NotThere
		}
		return ""
	}
	return ""
}
