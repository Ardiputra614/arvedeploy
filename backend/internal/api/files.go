package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/rbac"
	"github.com/arvedeploy/arvedeploy/internal/runtime"
)

// maxFileBytes matches files.MaxFileSize in the root helper.
const maxFileBytes = 50 << 20

// apiBinary is the path the sudoers rule allows for "files".
const apiBinary = "/opt/arvedeploy/arvedeploy-api"

// FilesRunner runs "arvedeploy-api files ARGS..." and returns its exit code.
type FilesRunner func(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) (code int, stderr string, err error)

func (s *Server) runFiles(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) (int, string, error) {
	if s.Files != nil {
		return s.Files(ctx, stdin, stdout, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var cmd *exec.Cmd
	if s.Cfg.RuntimeUseSudo {
		cmd = exec.CommandContext(ctx, "sudo", append([]string{"-n", apiBinary, "files"}, args...)...) //nolint:gosec // fixed helper
	} else {
		exe, err := os.Executable()
		if err != nil {
			return 0, "", err
		}
		cmd = exec.CommandContext(ctx, exe, append([]string{"files"}, args...)...) //nolint:gosec // own binary
	}
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), strings.TrimSpace(stderr.String()), nil
	}
	return 0, strings.TrimSpace(stderr.String()), err
}

// filesError maps the helper's exit codes (cmd/arvedeploy-api/filescmd.go).
func filesError(w http.ResponseWriter, code int, stderr string) {
	msg := strings.TrimPrefix(stderr, "files: ")
	switch code {
	case 2:
		writeError(w, http.StatusNotFound, "file or folder not found")
	case 3:
		writeError(w, http.StatusBadRequest, "invalid path")
	case 4:
		writeError(w, http.StatusConflict, "this project has no data folder yet; deploy it first")
	case 5:
		writeError(w, http.StatusRequestEntityTooLarge, "file is larger than 50 MB")
	case 6:
		writeError(w, http.StatusConflict, "a file or folder with that name already exists")
	case 7:
		writeError(w, http.StatusBadRequest, "not a regular file")
	case 8:
		writeError(w, http.StatusBadRequest, "upload incomplete; file not changed")
	default:
		if msg == "" {
			msg = "file operation failed"
		}
		writeError(w, http.StatusInternalServerError, msg)
	}
}

// filesProject authorizes a file-manager request. Files can hold secrets
// (.env, SQLite), so even listing needs project update rights.
func (s *Server) filesProject(w http.ResponseWriter, r *http.Request) (*models.Project, string, bool) {
	id := r.PathValue("id")
	actorID, err := s.authorize(r, rbac.PermProjectUpdate, id)
	if err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return nil, "", false
	}
	proj, err := s.Store.GetProject(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return nil, "", false
	}
	if !proj.Preset.IsNative() {
		writeError(w, http.StatusBadRequest, "static projects have no data folder")
		return nil, "", false
	}
	return proj, actorID, true
}

func validFilePath(p string) bool {
	return len(p) <= 4096 && !strings.ContainsRune(p, 0) && !strings.Contains(p, "\n")
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	proj, _, ok := s.filesProject(w, r)
	if !ok {
		return
	}
	p := r.URL.Query().Get("path")
	if !validFilePath(p) {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	var out bytes.Buffer
	code, stderr, err := s.runFiles(r.Context(), nil, &out, "list", runtime.AppKey(proj.ID), p)
	if err != nil || code != 0 {
		if err != nil {
			s.Logger.Error("file list failed", "project", proj.ID, "error", err)
		}
		filesError(w, code, stderr)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"path":`))
	pathJSON, _ := json.Marshal(path.Clean("/" + p))
	_, _ = w.Write(pathJSON)
	_, _ = w.Write([]byte(`,"entries":`))
	entries := bytes.TrimSpace(out.Bytes())
	if len(entries) == 0 || string(entries) == "null" {
		entries = []byte("[]")
	}
	_, _ = w.Write(entries)
	_, _ = w.Write([]byte("}"))
}

func (s *Server) handleReadFile(w http.ResponseWriter, r *http.Request) {
	proj, _, ok := s.filesProject(w, r)
	if !ok {
		return
	}
	p := r.URL.Query().Get("path")
	if !validFilePath(p) || strings.Trim(p, "/") == "" {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	// Buffer so an error can still be reported as JSON (files are <= 50 MB).
	var out bytes.Buffer
	code, stderr, err := s.runFiles(r.Context(), nil, &out, "read", runtime.AppKey(proj.ID), p)
	if err != nil || code != 0 {
		filesError(w, code, stderr)
		return
	}
	name := path.Base("/" + p)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", strings.ReplaceAll(name, `"`, "")))
	}
	_, _ = w.Write(out.Bytes())
}

func (s *Server) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	proj, actorID, ok := s.filesProject(w, r)
	if !ok {
		return
	}
	p := r.URL.Query().Get("path")
	if !validFilePath(p) || strings.Trim(p, "/") == "" {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	// The helper checks the exact length, so a dropped upload never replaces
	// the file with a truncated one.
	if r.ContentLength < 0 {
		writeError(w, http.StatusLengthRequired, "Content-Length is required")
		return
	}
	if r.ContentLength > maxFileBytes {
		filesError(w, 5, "")
		return
	}
	body := http.MaxBytesReader(w, r.Body, maxFileBytes+1)
	code, stderr, err := s.runFiles(r.Context(), body, io.Discard, "write", runtime.AppKey(proj.ID), p, fmt.Sprint(r.ContentLength))
	if err != nil && code == 0 {
		code = 8
	}
	if err != nil || code != 0 {
		filesError(w, code, stderr)
		return
	}
	s.auditFiles(r.Context(), actorID, proj.ID, "project.file_write", p)
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

type fileOpRequest struct {
	Path string `json:"path"`
	From string `json:"from"`
	To   string `json:"to"`
}

func (s *Server) handleFileOp(op string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		proj, actorID, ok := s.filesProject(w, r)
		if !ok {
			return
		}
		var req fileOpRequest
		if r.Method == http.MethodDelete {
			req.Path = r.URL.Query().Get("path")
		} else if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}
		args := []string{op, runtime.AppKey(proj.ID)}
		target := req.Path
		if op == "rename" {
			args = append(args, req.From, req.To)
			target = req.From + " -> " + req.To
			if !validFilePath(req.From) || !validFilePath(req.To) || strings.Trim(req.From, "/") == "" || strings.Trim(req.To, "/") == "" {
				writeError(w, http.StatusBadRequest, "invalid path")
				return
			}
		} else {
			if !validFilePath(req.Path) || strings.Trim(req.Path, "/") == "" {
				writeError(w, http.StatusBadRequest, "invalid path")
				return
			}
			args = append(args, req.Path)
		}
		code, stderr, err := s.runFiles(r.Context(), nil, io.Discard, args...)
		if err != nil || code != 0 {
			filesError(w, code, stderr)
			return
		}
		s.auditFiles(r.Context(), actorID, proj.ID, "project.file_"+op, target)
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func (s *Server) auditFiles(ctx context.Context, actorID, projectID, action, target string) {
	audID, _ := crypto.RandomHex(8)
	meta, _ := json.Marshal(map[string]string{"path": target})
	_ = s.Store.RecordAudit(ctx, &models.AuditLog{
		ID: "aud_" + audID, ActorID: actorID, Action: action, ResourceType: "project",
		ResourceID: projectID, MetadataJSON: string(meta), CreatedAt: time.Now().UTC(),
	})
}
