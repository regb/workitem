package coordinator

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"
)

const (
	// slowWriteThreshold is how long a write may wait or run unremarked.
	slowWriteThreshold = time.Second
	// slowWriteSettle gathers what one stall delayed into one line: the
	// write that was slow, and those that waited for it.
	slowWriteSettle = time.Second
	// slowWriteInterval bounds the log to a line per interval.
	slowWriteInterval = 10 * time.Second
	// slowWritesShown is how many writes a line names, the slowest first.
	slowWritesShown = 3
)

// slowWrites logs the writes that took long, by operation and never by what
// they wrote: a disk stall is otherwise only seen as a slow command. Lines
// are written later, by a timer, so noting a write holds up nobody, even one
// that still holds the domain lock.
type slowWrites struct {
	threshold, settle, interval time.Duration
	write                       func(line string)

	mu      sync.Mutex
	slowest []slowWrite
	count   int
	since   time.Time
	last    time.Time
	timer   *time.Timer
}

type slowWrite struct {
	took time.Duration
	text string
}

func newSlowWrites() *slowWrites {
	return &slowWrites{threshold: slowWriteThreshold, settle: slowWriteSettle, interval: slowWriteInterval, write: func(line string) { fmt.Fprintln(os.Stderr, line) }}
}

// slow reports whether any of the durations is worth logging.
func (s *slowWrites) slow(took ...time.Duration) bool {
	return s != nil && slices.Max(took) >= s.threshold
}

// note keeps a slow write for the next line.
func (s *slowWrites) note(took time.Duration, format string, args ...any) {
	write := slowWrite{took: took, text: fmt.Sprintf(format, args...)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.count == 0 {
		s.since = time.Now()
	}
	s.count++
	s.slowest = append(s.slowest, write)
	slices.SortStableFunc(s.slowest, func(a, b slowWrite) int { return int(b.took - a.took) })
	s.slowest = s.slowest[:min(len(s.slowest), slowWritesShown)]
	if s.timer == nil {
		s.timer = time.AfterFunc(max(s.settle, time.Until(s.last.Add(s.interval))), s.flush)
	}
}

// flush writes what was noted since the last line, if anything.
func (s *slowWrites) flush() {
	if s == nil {
		return
	}
	s.mu.Lock()
	slowest, count, since := s.slowest, s.count, s.since
	s.slowest, s.count, s.last = nil, 0, time.Now()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	if count == 0 {
		return
	}
	texts := make([]string, 0, len(slowest)+1)
	for _, write := range slowest {
		texts = append(texts, write.text)
	}
	if more := count - len(slowest); more > 0 {
		texts = append(texts, fmt.Sprintf("and %d more", more))
	}
	s.write(fmt.Sprintf("wi: slow writes at %s: %s", since.UTC().Format(time.RFC3339), strings.Join(texts, "; ")))
}

func shownDuration(d time.Duration) time.Duration { return d.Round(time.Millisecond) }

// domainLock is the lock domain writes are made under, one operation at a
// time. It notes the operations that waited for it, or held it, for long.
type domainLock struct {
	mu     sync.Mutex
	slow   *slowWrites
	holder atomic.Pointer[string]

	// What the holder is doing, written and read while holding mu.
	operation string
	behind    string
	waited    time.Duration
	taken     time.Time
}

// LockFor takes the lock for a named operation.
func (l *domainLock) LockFor(operation string) {
	asked := time.Now()
	behind := ""
	if holder := l.holder.Load(); holder != nil {
		behind = *holder
	}
	l.mu.Lock()
	l.taken = time.Now()
	l.operation, l.behind, l.waited = operation, behind, l.taken.Sub(asked)
	l.holder.Store(&operation)
}

func (l *domainLock) Lock() { l.LockFor("an unnamed operation") }

func (l *domainLock) Unlock() {
	operation, behind, waited, held := l.operation, l.behind, l.waited, time.Since(l.taken)
	l.holder.Store(nil)
	l.mu.Unlock()
	if !l.slow.slow(waited, held) {
		return
	}
	if behind != "" {
		behind = " behind " + behind
	}
	l.slow.note(waited+held, "%s held the domain lock %s after waiting %s%s", operation, shownDuration(held), shownDuration(waited), behind)
}

// as is the lock taken for one operation, for code given a sync.Locker.
func (l *domainLock) as(operation string) sync.Locker {
	return namedDomainLock{l, operation}
}

type namedDomainLock struct {
	*domainLock
	operation string
}

func (l namedDomainLock) Lock() { l.LockFor(l.operation) }

// timedBolt is the database, noting its slow write transactions.
type timedBolt struct {
	*bolt.DB
	slow *slowWrites
}

// Update is bolt's, timed: the wait for other write transactions, the
// transaction itself, and its commit, which writes to the disk.
func (d timedBolt) Update(fn func(*bolt.Tx) error) error {
	asked := time.Now()
	began, ran := asked, asked
	err := d.DB.Update(func(tx *bolt.Tx) error {
		began = time.Now()
		defer func() { ran = time.Now() }()
		return fn(tx)
	})
	if done := time.Now(); d.slow.slow(done.Sub(asked)) {
		d.slow.note(done.Sub(asked), "the transaction of %s waited %s, ran %s and committed in %s", callerName(), shownDuration(began.Sub(asked)), shownDuration(ran.Sub(began)), shownDuration(done.Sub(ran)))
	}
	return err
}

// callerName names the function that called its caller's exported method.
func callerName() string {
	pcs := make([]uintptr, 1)
	if runtime.Callers(3, pcs) == 0 {
		return "an unknown function"
	}
	frame, _ := runtime.CallersFrames(pcs).Next()
	name := frame.Function
	name = name[strings.LastIndex(name, "/")+1:]
	return strings.TrimPrefix(name, "coordinator.")
}
