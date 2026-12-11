package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
)

// TerminalStarter builds the shell command for a project terminal. It is
// implemented by runtime.Manager; tests inject their own.
type TerminalStarter interface {
	TerminalCommand(spec runtime.TerminalSpec) (*exec.Cmd, func(), error)
}

// Limits follow docs/SECURITY.md section 7: short sessions, and one shell at
// a time on a small (2 GB) server.
const (
	terminalIdleTimeout    = 10 * time.Minute
	terminalMaxDuration    = 30 * time.Minute
	terminalPingInterval   = 30 * time.Second
	terminalPongWait       = 75 * time.Second
	terminalWriteWait      = 10 * time.Second
	terminalMaxMessage     = 64 << 10
	terminalPerUserLimit   = 1
	terminalTotalLimit     = 1
	terminalKillGrace      = 3 * time.Second
	terminalSessionRecheck = 30 * time.Second
)

// terminalLimits can be shortened by tests.
type terminalLimits struct {
	idle    time.Duration
	maxLife time.Duration
	tick    time.Duration
}

// TerminalRegistry tracks open terminals so logout can close them at once and
// the number of shells per user and per server stays bounded.
type TerminalRegistry struct {
	mu       sync.Mutex
	sessions map[*terminalSession]struct{}
}

type terminalSession struct {
	userID    string
	tokenHash string
	projectID string
	stop      func(reason string)
}

func (tr *TerminalRegistry) add(ts *terminalSession) error {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.sessions == nil {
		tr.sessions = map[*terminalSession]struct{}{}
	}
	perUser := 0
	for s := range tr.sessions {
		if s.userID == ts.userID {
			perUser++
		}
	}
	if perUser >= terminalPerUserLimit {
		return errors.New("You already have a terminal open (another tab?). Close it first.")
	}
	if len(tr.sessions) >= terminalTotalLimit {
		return errors.New("Another terminal is open on this server. Close it first.")
	}
	tr.sessions[ts] = struct{}{}
	return nil
}

func (tr *TerminalRegistry) remove(ts *terminalSession) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	delete(tr.sessions, ts)
}

// CloseSession closes every terminal opened with the given login session.
func (tr *TerminalRegistry) CloseSession(tokenHash, reason string) {
	tr.mu.Lock()
	var hits []*terminalSession
	for s := range tr.sessions {
		if s.tokenHash == tokenHash {
			hits = append(hits, s)
		}
	}
	tr.mu.Unlock()
	for _, s := range hits {
		s.stop(reason)
	}
}

// CloseProject closes every terminal opened on the given project.
func (tr *TerminalRegistry) CloseProject(projectID, reason string) {
	tr.mu.Lock()
	var hits []*terminalSession
	for s := range tr.sessions {
		if s.projectID == projectID {
			hits = append(hits, s)
		}
	}
	tr.mu.Unlock()
	for _, s := range hits {
		s.stop(reason)
	}
}

// Count reports how many terminals are open (tests and diagnostics).
func (tr *TerminalRegistry) Count() int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return len(tr.sessions)
}

func (s *Server) terminals() *TerminalRegistry {
	s.termOnce.Do(func() {
		if s.Terminals == nil {
			s.Terminals = &TerminalRegistry{}
		}
	})
	return s.Terminals
}

func (s *Server) terminalStarter() TerminalStarter {
	if s.Terminal != nil {
		return s.Terminal
	}
	if s.Runtime != nil {
		return s.Runtime
	}
	return nil
}

func (s *Server) terminalLimits() terminalLimits {
	if s.termLimits != nil {
		return *s.termLimits
	}
	return terminalLimits{idle: terminalIdleTimeout, maxLife: terminalMaxDuration, tick: terminalSessionRecheck}
}

// sameOriginWebSocket accepts only browsers on the panel's own address, so
// another site cannot open a terminal with the owner's cookie.
func sameOriginWebSocket(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

type terminalControl struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// handleTerminal opens an interactive shell for a project over a WebSocket.
// The shell runs as the project's app identity in its active release, never
// as root, and only the server owner may open one. Each session is audited.
func (s *Server) handleTerminal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermServerManage, "")
	if err != nil {
		writeError(w, http.StatusForbidden, "only the server owner can open a terminal")
		return
	}
	proj, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	if !proj.Preset.IsNative() {
		writeError(w, http.StatusBadRequest, "static projects have no app process to open a terminal in")
		return
	}
	starter := s.terminalStarter()
	if starter == nil {
		writeError(w, http.StatusNotImplemented, "the terminal is not configured on this server")
		return
	}
	if !websocket.IsWebSocketUpgrade(r) {
		writeError(w, http.StatusBadRequest, "websocket upgrade required")
		return
	}
	if !sameOriginWebSocket(r) {
		writeError(w, http.StatusForbidden, "origin not allowed")
		return
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	token := cookie.Value
	tokenHash := crypto.TokenHash(token)

	upgrader := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 32 << 10,
		CheckOrigin:     sameOriginWebSocket,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already wrote the HTTP error.
	}
	// The HTTP server's read/write timeouts were set on the connection before
	// the upgrade; this long-lived socket manages its own deadlines.
	_ = conn.NetConn().SetDeadline(time.Time{})
	conn.SetReadLimit(terminalMaxMessage)

	var writeMu sync.Mutex
	writeJSONMsg := func(v any) {
		data, _ := json.Marshal(v)
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(terminalWriteWait))
		_ = conn.WriteMessage(websocket.TextMessage, data)
	}
	fail := func(msg string) {
		writeJSONMsg(map[string]string{"type": "error", "message": msg})
		writeMu.Lock()
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(terminalWriteWait))
		writeMu.Unlock()
		_ = conn.Close()
	}

	// Detach from the request: the session outlives nothing but itself.
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()

	rel, err := s.Store.GetActiveRelease(ctx, proj.ID)
	if err != nil {
		fail("This project has no active release yet. Deploy it first.")
		return
	}
	env, err := s.runtimeEnv(ctx, proj.ID)
	if err != nil {
		s.Logger.Error("terminal environment", "project", proj.ID, "error", err)
		fail("Could not load the project's environment variables.")
		return
	}

	suffix, _ := crypto.RandomHex(6)
	ts := &terminalSession{userID: actorID, tokenHash: tokenHash, projectID: proj.ID}
	var (
		stopOnce   sync.Once
		stopReason string
		stopped    = make(chan struct{})
	)
	ts.stop = func(reason string) {
		stopOnce.Do(func() {
			stopReason = reason
			close(stopped)
		})
	}
	if err := s.terminals().add(ts); err != nil {
		fail(err.Error())
		return
	}
	defer s.terminals().remove(ts)

	cmd, cleanup, err := starter.TerminalCommand(runtime.TerminalSpec{
		ProjectID: proj.ID, ReleaseDir: rel.ArtifactPath, Port: rel.Port, Env: env, Suffix: suffix,
	})
	if err != nil {
		if errors.Is(err, runtime.ErrTerminalUnsupported) {
			fail("The terminal needs the systemd runtime mode on this server.")
		} else {
			s.Logger.Error("terminal prepare", "project", proj.ID, "error", err)
			fail("Could not prepare the terminal: " + err.Error())
		}
		return
	}
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		cleanup()
		s.Logger.Error("terminal start", "project", proj.ID, "error", err)
		fail("Could not start the terminal.")
		return
	}

	started := time.Now().UTC()
	s.auditTerminal(ctx, actorID, "terminal.open", proj.ID, map[string]any{"release_id": rel.ID, "session": suffix})

	exited := make(chan int, 1)
	go func() {
		code := 0
		if err := cmd.Wait(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				code = -1
			}
		}
		exited <- code
	}()

	var lastInput sync.Mutex
	lastInputAt := time.Now()
	touch := func() {
		lastInput.Lock()
		lastInputAt = time.Now()
		lastInput.Unlock()
	}
	idleFor := func() time.Duration {
		lastInput.Lock()
		defer lastInput.Unlock()
		return time.Since(lastInputAt)
	}

	// Shell output -> browser.
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		buf := make([]byte, 32<<10)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				writeMu.Lock()
				_ = conn.SetWriteDeadline(time.Now().Add(terminalWriteWait))
				werr := conn.WriteMessage(websocket.BinaryMessage, buf[:n])
				writeMu.Unlock()
				if werr != nil {
					ts.stop("disconnected")
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// Browser -> shell input and resize.
	_ = conn.SetReadDeadline(time.Now().Add(terminalPongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(terminalPongWait))
	})
	go func() {
		for {
			mt, data, err := conn.ReadMessage()
			if err != nil {
				ts.stop("disconnected")
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(terminalPongWait))
			switch mt {
			case websocket.BinaryMessage:
				touch()
				if _, err := ptmx.Write(data); err != nil {
					ts.stop("shell_closed")
					return
				}
			case websocket.TextMessage:
				var ctl terminalControl
				if json.Unmarshal(data, &ctl) != nil {
					continue
				}
				if ctl.Type == "resize" && ctl.Cols > 0 && ctl.Rows > 0 && ctl.Cols <= 1000 && ctl.Rows <= 500 {
					_ = pty.Setsize(ptmx, &pty.Winsize{Rows: ctl.Rows, Cols: ctl.Cols})
				}
			}
		}
	}()

	limits := s.terminalLimits()
	ticker := time.NewTicker(limits.tick)
	defer ticker.Stop()
	pingTicker := time.NewTicker(terminalPingInterval)
	defer pingTicker.Stop()

	exitCode := 0
	reason := ""
loop:
	for {
		select {
		case code := <-exited:
			exitCode = code
			reason = "exited"
			break loop
		case <-stopped:
			reason = stopReason
			break loop
		case <-pingTicker.C:
			writeMu.Lock()
			err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(terminalWriteWait))
			writeMu.Unlock()
			if err != nil {
				reason = "disconnected"
				break loop
			}
		case <-ticker.C:
			if idleFor() >= limits.idle {
				reason = "idle"
				break loop
			}
			if time.Since(started) >= limits.maxLife {
				reason = "max_duration"
				break loop
			}
			if _, ok := s.Sessions.Get(ctx, token); !ok {
				reason = "logged_out"
				break loop
			}
		}
	}

	if reason != "exited" {
		// Hang up the terminal; the helper chain exits on SIGHUP. Escalate if
		// it does not.
		_ = ptmx.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGHUP)
		}
		select {
		case exitCode = <-exited:
		case <-time.After(terminalKillGrace):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			select {
			case exitCode = <-exited:
			case <-time.After(terminalKillGrace):
			}
		}
	} else {
		// Let the last output reach the browser before closing.
		select {
		case <-outputDone:
		case <-time.After(time.Second):
		}
		_ = ptmx.Close()
	}
	cleanup()

	writeJSONMsg(map[string]any{"type": "exit", "reason": reason, "code": exitCode})
	writeMu.Lock()
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, reason), time.Now().Add(terminalWriteWait))
	writeMu.Unlock()
	_ = conn.Close()

	s.auditTerminal(ctx, actorID, "terminal.close", proj.ID, map[string]any{
		"release_id": rel.ID, "session": suffix, "reason": reason,
		"duration_seconds": int(time.Since(started).Seconds()),
	})
}

func (s *Server) auditTerminal(ctx context.Context, actorID, action, projectID string, meta map[string]any) {
	data, _ := json.Marshal(meta)
	audID, _ := crypto.RandomHex(8)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.Store.RecordAudit(ctx, &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: action, ResourceType: "project",
		ResourceID: projectID, MetadataJSON: string(data), CreatedAt: time.Now().UTC(),
	}); err != nil {
		s.Logger.Warn("terminal audit failed", "action", action, "project", projectID, "error", err)
	}
}
