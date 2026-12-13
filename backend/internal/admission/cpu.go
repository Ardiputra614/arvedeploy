package admission

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// cpuTimes is the aggregate "cpu" line of /proc/stat, reduced to busy and total jiffies.
type cpuTimes struct{ busy, total uint64 }

// readCPUTimes parses the first "cpu " line of a /proc/stat style file.
// idle and iowait count as not busy; every other column counts as busy.
func readCPUTimes(path string) (cpuTimes, bool) {
	f, err := os.Open(path)
	if err != nil {
		return cpuTimes{}, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 || fields[0] != "cpu" {
			continue
		}
		var t cpuTimes
		for i, v := range fields[1:] {
			if i >= 8 { // guest and guest_nice are already included in user and nice
				break
			}
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				return cpuTimes{}, false
			}
			t.total += n
			if i != 3 && i != 4 { // 3 = idle, 4 = iowait
				t.busy += n
			}
		}
		return t, t.total > 0
	}
	return cpuTimes{}, false
}

// cpuPercent turns two readings into a busy percentage (0-100).
func cpuPercent(prev, cur cpuTimes) float64 {
	if cur.total <= prev.total || cur.busy < prev.busy {
		return 0
	}
	p := 100 * float64(cur.busy-prev.busy) / float64(cur.total-prev.total)
	if p > 100 {
		p = 100
	}
	return p
}

// cpuSampler keeps the last /proc/stat reading so each Snapshot measures CPU use since the
// previous call. On the first call, or after a long gap, it takes a short fresh sample instead,
// so the figure always describes the last few seconds.
type cpuSampler struct {
	mu     sync.Mutex
	path   string
	last   cpuTimes
	lastAt time.Time
	now    func() time.Time
	sleep  func(time.Duration)
}

const (
	cpuMinWindow = 500 * time.Millisecond
	cpuMaxWindow = 30 * time.Second
	cpuShortWait = 250 * time.Millisecond
)

func (s *cpuSampler) percent() (float64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	prev, prevAt := s.last, s.lastAt
	if prevAt.IsZero() || now.Sub(prevAt) > cpuMaxWindow {
		p, ok := readCPUTimes(s.path)
		if !ok {
			return 0, false
		}
		s.sleep(cpuShortWait)
		prev, prevAt, now = p, now, s.now()
	} else if now.Sub(prevAt) < cpuMinWindow {
		// Called again right away: wait a little so the window is not too short to measure.
		s.sleep(cpuMinWindow - now.Sub(prevAt))
		now = s.now()
	}
	cur, ok := readCPUTimes(s.path)
	if !ok {
		return 0, false
	}
	s.last, s.lastAt = cur, now
	return cpuPercent(prev, cur), true
}

var hostCPU = &cpuSampler{path: "/proc/stat", now: time.Now, sleep: time.Sleep}
