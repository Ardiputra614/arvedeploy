// Package cloudflare puts one hostname behind a Cloudflare Tunnel that already
// runs on this server, with Cloudflare Access in front of it.
//
// It only ever adds. Hostnames, applications and DNS records that somebody
// else made are read, never changed, and Remove deletes only what the state
// file says was made here.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const DefaultAPI = "https://api.cloudflare.com/client/v4"

// The token's permissions, named as the Cloudflare dashboard names them.
const (
	permTunnel = "Account > Cloudflare Tunnel > Edit"
	permAccess = "Account > Access: Apps and Policies > Edit"
	permZone   = "Zone > Zone > Read"
	permDNS    = "Zone > DNS > Edit"
)

// TokenURL opens Cloudflare's token form with the four permissions filled in.
func TokenURL() string {
	keys := `[{"key":"argotunnel","type":"edit"},{"key":"access","type":"edit"},{"key":"zone","type":"read"},{"key":"dns","type":"edit"}]`
	return "https://dash.cloudflare.com/profile/api-tokens?permissionGroupKeys=" + url.QueryEscape(keys) +
		"&accountId=*&zoneId=all&name=arvedeploy"
}

var tokenShape = regexp.MustCompile(`^[A-Za-z0-9_-]{30,200}$`)

// Client talks to the Cloudflare API. The token stays in memory.
type Client struct {
	base  string
	token string
	http  *http.Client
}

func NewClient(base, token string) (*Client, error) {
	token = strings.TrimSpace(token)
	if !tokenShape.MatchString(token) {
		return nil, errors.New("itu bukan token API Cloudflare")
	}
	if base == "" {
		base = DefaultAPI
	}
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{
		Timeout: 30 * time.Second,
		// The token goes to the API and nowhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

type apiError struct {
	status int
	perm   string
	text   string
}

func (e *apiError) Error() string {
	switch {
	case e.status == http.StatusUnauthorized || e.status == http.StatusForbidden:
		return fmt.Sprintf("Cloudflare menolak token ini; pastikan izinnya ada: %s (%s)", e.perm, e.text)
	case e.status == http.StatusTooManyRequests:
		return "Cloudflare sedang membatasi permintaan; coba lagi beberapa menit lagi"
	}
	return fmt.Sprintf("Cloudflare menjawab %d: %s", e.status, e.text)
}

func isNotFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.status == http.StatusNotFound
}

type envelope struct {
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Info struct {
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

func (c *Client) do(ctx context.Context, perm, method, path string, body, result any) (*envelope, error) {
	var in io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		in = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, in)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tidak bisa menghubungi Cloudflare: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	var env envelope
	decodeErr := json.Unmarshal(raw, &env)
	if resp.StatusCode/100 != 2 || decodeErr != nil || !env.Success {
		texts := []string{}
		for _, e := range env.Errors {
			texts = append(texts, fmt.Sprintf("%s [%d]", e.Message, e.Code))
		}
		if len(texts) == 0 {
			texts = append(texts, "jawaban tidak dikenal")
		}
		return nil, &apiError{status: resp.StatusCode, perm: perm, text: strings.Join(texts, "; ")}
	}
	if result != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, result); err != nil {
			return nil, fmt.Errorf("jawaban Cloudflare tidak terbaca: %w", err)
		}
	}
	return &env, nil
}

type zone struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Account struct {
		ID string `json:"id"`
	} `json:"account"`
}

// findZone returns the closest domain above host that this token can see.
func (c *Client) findZone(ctx context.Context, host string) (*zone, error) {
	labels := strings.Split(host, ".")
	for i := 0; i+2 <= len(labels); i++ {
		name := strings.Join(labels[i:], ".")
		var zones []zone
		if _, err := c.do(ctx, permZone, http.MethodGet, "/zones?name="+url.QueryEscape(name), nil, &zones); err != nil {
			return nil, err
		}
		for _, z := range zones {
			if strings.EqualFold(z.Name, name) {
				return &z, nil
			}
		}
	}
	return nil, fmt.Errorf("domain %s tidak ada di akun Cloudflare token ini", host)
}

// tunnelConfig keeps everything it does not understand exactly as it was read.
type tunnelConfig struct {
	source  string
	raw     json.RawMessage
	rest    map[string]json.RawMessage
	ingress []json.RawMessage
}

type ingressRule struct {
	Hostname string `json:"hostname"`
	Path     string `json:"path"`
	Service  string `json:"service"`
}

func (t *tunnelConfig) rules() []ingressRule {
	out := make([]ingressRule, len(t.ingress))
	for i, raw := range t.ingress {
		_ = json.Unmarshal(raw, &out[i])
	}
	return out
}

func tunnelPath(account, tunnel string) string {
	return "/accounts/" + url.PathEscape(account) + "/cfd_tunnel/" + url.PathEscape(tunnel)
}

func (c *Client) tunnelConfig(ctx context.Context, account, tunnel string) (*tunnelConfig, error) {
	var got struct {
		Source string          `json:"source"`
		Config json.RawMessage `json:"config"`
	}
	if _, err := c.do(ctx, permTunnel, http.MethodGet, tunnelPath(account, tunnel)+"/configurations", nil, &got); err != nil {
		return nil, err
	}
	t := &tunnelConfig{source: got.Source, raw: got.Config, rest: map[string]json.RawMessage{}}
	if len(got.Config) > 0 && string(got.Config) != "null" {
		if err := json.Unmarshal(got.Config, &t.rest); err != nil {
			return nil, fmt.Errorf("isi tunnel tidak terbaca: %w", err)
		}
	}
	if raw, ok := t.rest["ingress"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &t.ingress); err != nil {
			return nil, fmt.Errorf("daftar alamat tunnel tidak terbaca: %w", err)
		}
	}
	delete(t.rest, "ingress")
	return t, nil
}

func (c *Client) putTunnelConfig(ctx context.Context, account, tunnel string, t *tunnelConfig) error {
	config := map[string]any{"ingress": t.ingress}
	for key, value := range t.rest {
		config[key] = value
	}
	_, err := c.do(ctx, permTunnel, http.MethodPut, tunnelPath(account, tunnel)+"/configurations", map[string]any{"config": config}, nil)
	return err
}

func (c *Client) tunnelName(ctx context.Context, account, tunnel string) (string, error) {
	var got struct {
		Name string `json:"name"`
	}
	_, err := c.do(ctx, permTunnel, http.MethodGet, tunnelPath(account, tunnel), nil, &got)
	return got.Name, err
}

type accessApp struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Domain       string   `json:"domain"`
	SelfHosted   []string `json:"self_hosted_domains"`
	Destinations []struct {
		Type string `json:"type"`
		URI  string `json:"uri"`
	} `json:"destinations"`
	Policies []accessPolicy `json:"policies"`
}

type accessPolicy struct {
	Decision string                       `json:"decision"`
	Include  []map[string]json.RawMessage `json:"include"`
	Require  []map[string]json.RawMessage `json:"require"`
}

// covers says whether the application is about exactly this host and path.
func (a *accessApp) covers(uri string) bool {
	same := func(s string) bool {
		s = strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(s), "https://"), "/")
		return s == strings.ToLower(uri) || !strings.Contains(uri, "/") && s == uri+"/*"
	}
	for _, d := range a.Destinations {
		if same(d.URI) {
			return true
		}
	}
	for _, d := range a.SelfHosted {
		if same(d) {
			return true
		}
	}
	return same(a.Domain)
}

// open says whether somebody can pass without logging in, or whether every
// login of the account is let through.
func (a *accessApp) open() bool {
	for _, p := range a.Policies {
		if p.Decision == "bypass" {
			return true
		}
		if p.Decision != "allow" || len(p.Require) > 0 {
			continue
		}
		for _, rule := range p.Include {
			if _, everyone := rule["everyone"]; everyone {
				return true
			}
		}
	}
	return false
}

func (a *accessApp) bypassed() bool {
	return len(a.Policies) > 0 && a.Policies[0].Decision == "bypass"
}

func (a *accessApp) emails() []string {
	var out []string
	for _, p := range a.Policies {
		if p.Decision != "allow" {
			continue
		}
		for _, rule := range p.Include {
			var email struct {
				Email string `json:"email"`
			}
			if raw, ok := rule["email"]; ok && json.Unmarshal(raw, &email) == nil && email.Email != "" {
				out = append(out, email.Email)
			}
		}
	}
	return out
}

func accessPath(account string) string {
	return "/accounts/" + url.PathEscape(account) + "/access"
}

func (c *Client) accessApps(ctx context.Context, account string) ([]accessApp, error) {
	var all []accessApp
	for page := 1; page <= 50; page++ {
		var apps []accessApp
		env, err := c.do(ctx, permAccess, http.MethodGet, fmt.Sprintf("%s/apps?per_page=50&page=%d", accessPath(account), page), nil, &apps)
		if err != nil {
			return nil, err
		}
		all = append(all, apps...)
		if page >= env.Info.TotalPages {
			break
		}
	}
	return all, nil
}

func (c *Client) create(ctx context.Context, perm, path string, body any) (string, error) {
	var got struct {
		ID string `json:"id"`
	}
	if _, err := c.do(ctx, perm, http.MethodPost, path, body, &got); err != nil {
		return "", err
	}
	if got.ID == "" {
		return "", errors.New("Cloudflare tidak memberi ID untuk yang baru dibuat")
	}
	return got.ID, nil
}

type dnsRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
}

func dnsPath(zoneID string) string { return "/zones/" + url.PathEscape(zoneID) + "/dns_records" }

// addressRecords returns the records that decide where host points to.
func (c *Client) addressRecords(ctx context.Context, zoneID, host string) ([]dnsRecord, error) {
	var got, out []dnsRecord
	if _, err := c.do(ctx, permDNS, http.MethodGet, dnsPath(zoneID)+"?per_page=100&name="+url.QueryEscape(host), nil, &got); err != nil {
		return nil, err
	}
	for _, r := range got {
		if strings.EqualFold(r.Name, host) && (r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME") {
			out = append(out, r)
		}
	}
	return out, nil
}
