package runtime

import (
	"errors"
	"io"
	"os"
	"strings"
	"time"
)

// AppLog is the end of a release's stdout/stderr log, as shown in the panel.
type AppLog struct {
	Lines     []string  `json:"lines"`
	Size      int64     `json:"size"`
	UpdatedAt time.Time `json:"updated_at"`
	Truncated bool      `json:"truncated"`
}

const (
	appLogWindow  = 256 << 10
	appLogLineMax = 2000
)

// ReadAppLog returns up to maxLines last lines of a release's process log,
// reading at most the last 256 KB so a large log stays cheap to open. A
// missing log is reported as os.ErrNotExist.
func (m *Manager) ReadAppLog(projectID, releaseID string, maxLines int) (*AppLog, error) {
	if !safePathSegment(projectID) || !safePathSegment(releaseID) {
		return nil, errors.New("invalid release")
	}
	f, err := os.Open(m.LogPath(projectID, releaseID))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	out := &AppLog{Size: st.Size(), UpdatedAt: st.ModTime().UTC(), Lines: []string{}}
	start := int64(0)
	if st.Size() > appLogWindow {
		start = st.Size() - appLogWindow
		out.Truncated = true
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, appLogWindow))
	if err != nil {
		return nil, err
	}
	text := strings.ToValidUTF8(string(b), "?")
	if start > 0 {
		// Drop the partial first line that the window cut through.
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			text = text[i+1:]
		}
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
		out.Truncated = true
	}
	for _, l := range lines {
		l = strings.TrimRight(l, "\r")
		if len(l) > appLogLineMax {
			l = l[:appLogLineMax] + "…"
		}
		out.Lines = append(out.Lines, l)
	}
	if len(out.Lines) == 1 && out.Lines[0] == "" {
		out.Lines = out.Lines[:0]
	}
	return out, nil
}
