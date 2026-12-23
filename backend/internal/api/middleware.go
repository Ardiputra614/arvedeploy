package api

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/store"
)

type ctxKey string

const (
	ctxUserIDKey      ctxKey = "user_id"
	sessionCookieName        = "arvedeploy_session"
)

// Session is stored through the configured persistent store so logins survive
// API restarts and work across API instances sharing a database.
type Session = models.Session

type SessionManager struct {
	st store.Store
}

func NewSessionManager(st store.Store) *SessionManager {
	return &SessionManager{st: st}
}

func (sm *SessionManager) Put(ctx context.Context, token string, s Session) error {
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now().UTC()
	}
	s.TokenHash = crypto.TokenHash(token)
	// Opportunistic cleanup keeps the table bounded without a background job.
	_ = sm.st.DeleteExpiredSessions(ctx, time.Now().UTC())
	_ = sm.st.DeleteExpiredAuthFlows(ctx, time.Now().UTC())
	return sm.st.CreateSession(ctx, &s)
}

func (sm *SessionManager) Get(ctx context.Context, token string) (Session, bool) {
	s, err := sm.st.GetSession(ctx, crypto.TokenHash(token))
	if err != nil {
		return Session{}, false
	}
	if time.Now().UTC().After(s.ExpiresAt) {
		_ = sm.st.DeleteSession(ctx, s.TokenHash)
		return Session{}, false
	}
	return *s, true
}

func (sm *SessionManager) Delete(ctx context.Context, token string) error {
	return sm.st.DeleteSession(ctx, crypto.TokenHash(token))
}

type RateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*bucket
	rate    int
	window  time.Duration
	maxKeys int
}

type bucket struct {
	count int
	reset time.Time
}

const defaultRateLimiterMaxKeys = 4096

func NewRateLimiter(rate int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		buckets: make(map[string]*bucket),
		rate:    rate,
		window:  window,
		maxKeys: defaultRateLimiterMaxKeys,
	}
}

func (rl *RateLimiter) Allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := time.Now()
	b, ok := rl.buckets[key]
	if ok && now.Before(b.reset) {
		if b.count >= rl.rate {
			return false
		}
		b.count++
		return true
	}
	if !ok {
		rl.makeRoom(now)
	}
	rl.buckets[key] = &bucket{count: 1, reset: now.Add(rl.window)}
	return true
}

// Reset forgets key, for limits that count failures only: every attempt is
// counted first (so parallel ones cannot slip past) and a success clears it.
func (rl *RateLimiter) Reset(key string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	delete(rl.buckets, key)
}

// makeRoom keeps the in-memory bucket map bounded. It removes expired buckets
// first, then evicts the bucket closest to expiry so a flood of unique keys
// cannot grow memory without limit.
func (rl *RateLimiter) makeRoom(now time.Time) {
	if rl.maxKeys <= 0 || len(rl.buckets) < rl.maxKeys {
		return
	}
	for k, b := range rl.buckets {
		if now.After(b.reset) {
			delete(rl.buckets, k)
		}
	}
	if len(rl.buckets) < rl.maxKeys {
		return
	}
	var oldestKey string
	var oldestReset time.Time
	for k, b := range rl.buckets {
		if oldestKey == "" || b.reset.Before(oldestReset) {
			oldestKey = k
			oldestReset = b.reset
		}
	}
	delete(rl.buckets, oldestKey)
}

func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// API answers are data, never a page. nginx serves the dashboard with
		// its own policy (deploy/nginx/arvedeploy.conf.tmpl).
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookieName)
		if err != nil || c.Value == "" {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		sess, ok := s.Sessions.Get(r.Context(), c.Value)
		if !ok {
			writeError(w, http.StatusUnauthorized, "session expired")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			csrf := r.Header.Get("X-CSRF-Token")
			if csrf == "" || subtle.ConstantTimeCompare([]byte(csrf), []byte(sess.CSRFToken)) != 1 {
				writeError(w, http.StatusForbidden, "invalid csrf token")
				return
			}
		}
		ctx := context.WithValue(r.Context(), ctxUserIDKey, sess.UserID)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	remoteIP := net.ParseIP(host)
	if remoteIP == nil {
		return host
	}
	trusted := s != nil && s.Cfg != nil && len(s.Cfg.TrustedProxies) > 0
	isTrustedProxy := remoteIP.IsLoopback() || (trusted && ipInTrustedList(remoteIP, s.Cfg.TrustedProxies))
	if !isTrustedProxy {
		return host
	}
	// Only trust forwarding headers from trusted proxies.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		// Walk right-to-left and return the first non-trusted IP.
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			ip := net.ParseIP(cand)
			if ip == nil {
				continue
			}
			if ip.IsLoopback() || (trusted && ipInTrustedList(ip, s.Cfg.TrustedProxies)) {
				continue
			}
			return cand
		}
		// All hops trusted; use left-most valid IP.
		for _, p := range parts {
			cand := strings.TrimSpace(p)
			if net.ParseIP(cand) != nil {
				return cand
			}
		}
	}
	if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); xr != "" {
		if net.ParseIP(xr) != nil {
			return xr
		}
	}
	return host
}

func ipInTrustedList(ip net.IP, trusted []string) bool {
	for _, t := range trusted {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if pip := net.ParseIP(t); pip != nil {
			if pip.Equal(ip) {
				return true
			}
			continue
		}
		if _, cidr, err := net.ParseCIDR(t); err == nil && cidr.Contains(ip) {
			return true
		}
	}
	return false
}
