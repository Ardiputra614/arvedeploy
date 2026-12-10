package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTailLog(t *testing.T) {
	m := &Manager{ReleasesDir: t.TempDir()}
	if got := m.TailLog("p1", "r1", 5); got != nil {
		t.Fatalf("missing log: %v", got)
	}
	p := m.LogPath("p1", "r1")
	_ = os.MkdirAll(filepath.Dir(p), 0o750)
	var b strings.Builder
	for i := 0; i < 2000; i++ {
		b.WriteString("line ")
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString("\n")
	}
	b.WriteString("level=ERROR msg=konfigurasi err=\"DATABASE_URL wajib diisi\"\r\n\n")
	_ = os.WriteFile(p, []byte(b.String()), 0o640)
	got := m.TailLog("p1", "r1", 3)
	if len(got) != 3 || !strings.Contains(got[2], "DATABASE_URL wajib diisi") || strings.HasSuffix(got[2], "\r") {
		t.Fatalf("got %q", got)
	}
}
