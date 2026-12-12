package runtime

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadAppLog(t *testing.T) {
	m := &Manager{ReleasesDir: t.TempDir()}
	if _, err := m.ReadAppLog("p1", "r1", 10); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing log: %v", err)
	}
	if _, err := m.ReadAppLog("p1", "../x", 10); err == nil {
		t.Fatal("expected invalid release error")
	}
	p := m.LogPath("p1", "r1")
	_ = os.MkdirAll(filepath.Dir(p), 0o750)
	var b strings.Builder
	for b.Len() < 300<<10 {
		b.WriteString("baris biasa\n")
	}
	b.WriteString("level=ERROR msg=\"iPaymu gagal membuat tagihan\"\r\n")
	_ = os.WriteFile(p, []byte(b.String()), 0o640)
	got, err := m.ReadAppLog("p1", "r1", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 5 || !got.Truncated || got.Lines[4] != `level=ERROR msg="iPaymu gagal membuat tagihan"` {
		t.Fatalf("got %+v", got.Lines)
	}
}
