package admission

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadCPUTimesAndPercent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "stat")
	// user nice system idle iowait irq softirq steal guest guest_nice
	_ = os.WriteFile(p, []byte("cpu  100 0 100 700 100 0 0 0 50 0\ncpu0 1 1 1 1 1 0 0 0 0 0\n"), 0o600)
	a, ok := readCPUTimes(p)
	if !ok || a.total != 1000 || a.busy != 200 {
		t.Fatalf("parse: %+v %v", a, ok)
	}
	_ = os.WriteFile(p, []byte("cpu  250 0 150 950 150 0 0 0 0 0\n"), 0o600)
	b, _ := readCPUTimes(p)
	if got := cpuPercent(a, b); got != 40 { // busy +200 of total +500
		t.Fatalf("percent = %v, want 40", got)
	}
	if got := cpuPercent(b, a); got != 0 {
		t.Fatalf("counter going back must give 0, got %v", got)
	}
	if _, ok := readCPUTimes(filepath.Join(t.TempDir(), "missing")); ok {
		t.Fatal("missing file must fail")
	}
}

func TestCPUSamplerUsesPreviousReading(t *testing.T) {
	p := filepath.Join(t.TempDir(), "stat")
	_ = os.WriteFile(p, []byte("cpu  100 0 0 900 0 0 0 0 0 0\n"), 0o600)
	clock := time.Unix(1000, 0)
	var slept time.Duration
	s := &cpuSampler{path: p, now: func() time.Time { return clock }, sleep: func(d time.Duration) {
		slept += d
		clock = clock.Add(d)
		// work happens while waiting: 50 busy of 100 jiffies
		_ = os.WriteFile(p, []byte("cpu  150 0 0 950 0 0 0 0 0 0\n"), 0o600)
	}}
	if got, ok := s.percent(); !ok || got != 50 || slept != cpuShortWait {
		t.Fatalf("first call: %v %v slept %v", got, ok, slept)
	}
	// Five seconds later, no sleep: measured against the stored reading.
	clock = clock.Add(5 * time.Second)
	slept = 0
	_ = os.WriteFile(p, []byte("cpu  160 0 0 1040 0 0 0 0 0 0\n"), 0o600)
	if got, _ := s.percent(); got != 10 || slept != 0 {
		t.Fatalf("second call: %v slept %v", got, slept)
	}
}
