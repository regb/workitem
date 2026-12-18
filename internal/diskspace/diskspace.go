// Package diskspace watches the free space of the host filesystems wi and
// its slot drivers write to, so that a full disk is reported as such rather
// than through the failures it causes.
package diskspace

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Thresholds of a low filesystem: under LowFraction of its size free, but
// never more than LowBytes. On a small disk the fraction decides (5 GB on
// 100 GB); on a large one 10 GiB free is still a warning, not 5% of it.
const (
	LowBytes    = 10 << 30
	LowFraction = 0.05
)

// Interval is how often the daemon checks.
const Interval = time.Minute

// FreeFunc reads the space available to unprivileged users of the
// filesystem holding path, the filesystem's size, and an identity shared by
// every path on that filesystem.
type FreeFunc func(path string) (Usage, error)

// Usage is one filesystem's space.
type Usage struct {
	// Path is the first watched path found on the filesystem.
	Path string
	// Device identifies the filesystem: watched paths on one are checked once.
	Device uint64
	Free   uint64
	Total  uint64
}

// Low reports a filesystem under its threshold.
func (u Usage) Low() bool {
	if u.Total == 0 {
		return false
	}
	threshold := uint64(float64(u.Total) * LowFraction)
	if threshold > LowBytes {
		threshold = LowBytes
	}
	return u.Free < threshold
}

// Describe says how full a low filesystem is, for an error or a warning.
func (u Usage) Describe() string {
	return fmt.Sprintf("the host disk is nearly full (%s free of %s on the filesystem of %s)", Bytes(u.Free), Bytes(u.Total), u.Path)
}

// Bytes renders a size in GB or MB, as people read free space.
func Bytes(n uint64) string {
	switch {
	case n >= 10<<30:
		return fmt.Sprintf("%d GB", n>>30)
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	default:
		return fmt.Sprintf("%d MB", n>>20)
	}
}

// Monitor checks a set of paths. It logs once when a filesystem becomes
// low and once when it recovers.
type Monitor struct {
	// Paths are the directories to watch: wi's data and state, and where
	// slot drivers keep their storage. A missing path is skipped.
	Paths []string
	// Free reads a filesystem's space; Statfs when nil.
	Free FreeFunc
	// Log receives the transitions; none when nil.
	Log io.Writer

	mu   sync.Mutex
	low  map[uint64]bool
	last []Usage
	at   time.Time
}

// Check reads every watched filesystem now, logs transitions, and returns
// their space, low ones first.
func (m *Monitor) Check() []Usage {
	if m == nil {
		return nil
	}
	free := m.Free
	if free == nil {
		free = Statfs
	}
	seen := map[uint64]bool{}
	var usages []Usage
	for _, path := range m.Paths {
		if strings.TrimSpace(path) == "" {
			continue
		}
		u, err := free(path)
		if err != nil || seen[u.Device] {
			continue
		}
		seen[u.Device] = true
		u.Path = path
		usages = append(usages, u)
	}
	sort.SliceStable(usages, func(i, j int) bool { return usages[i].Low() && !usages[j].Low() })
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.low == nil {
		m.low = map[uint64]bool{}
	}
	for _, u := range usages {
		was := m.low[u.Device]
		switch {
		case u.Low() && !was:
			m.low[u.Device] = true
			m.logf("wi: %s; claims, releases and slots may fail until space is freed\n", u.Describe())
		case !u.Low() && was:
			delete(m.low, u.Device)
			m.logf("wi: the filesystem of %s has space again (%s free)\n", u.Path, Bytes(u.Free))
		}
	}
	m.last, m.at = usages, time.Now()
	return usages
}

func (m *Monitor) logf(format string, args ...any) {
	if m.Log != nil {
		fmt.Fprintf(m.Log, format, args...)
	}
}

// Low checks now and returns the first low filesystem, if any.
func (m *Monitor) Low() (Usage, bool) {
	for _, u := range m.Check() {
		if u.Low() {
			return u, true
		}
	}
	return Usage{}, false
}

// Note is Low's description, or "" while there is space: what an error of
// an operation that failed is prefixed with.
func (m *Monitor) Note() string {
	if u, ok := m.Low(); ok {
		return u.Describe()
	}
	return ""
}

// Statfs reads a path's filesystem with statfs(2).
func Statfs(path string) (Usage, error) {
	if _, err := os.Stat(path); err != nil {
		return Usage{}, err
	}
	return statfs(path)
}
