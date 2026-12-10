package admission

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMemAvailable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "meminfo")
	_ = os.WriteFile(p, []byte("MemTotal:        2014600 kB\nMemFree:          221084 kB\nMemAvailable:    1180332 kB\nBuffers:           50000 kB\n"), 0o600)
	got, ok := memAvailable(p)
	if !ok || got != 1180332*1024 {
		t.Fatalf("got %d %v", got, ok)
	}
	_ = os.WriteFile(p, []byte("MemTotal: 1 kB\n"), 0o600)
	if _, ok := memAvailable(p); ok {
		t.Fatal("expected no value")
	}
	if v, ok := memAvailable("/proc/meminfo"); ok && v == 0 {
		t.Fatal("zero MemAvailable on this host")
	}
}
