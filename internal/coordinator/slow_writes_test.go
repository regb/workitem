package coordinator

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/regb/workitem/internal/testutil"
	bolt "go.etcd.io/bbolt"
)

// slowLines collects the lines a slowWrites writes.
type slowLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *slowLines) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, line)
}

func (l *slowLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// A stall yields one line: the operation that held the lock, and the one that
// waited for it, with their waits and holds apart.
func TestAHeldDomainLockIsLoggedOnce(t *testing.T) {
	var out slowLines
	slow := newSlowWrites()
	slow.write, slow.threshold, slow.settle, slow.interval = out.add, 50*time.Millisecond, 200*time.Millisecond, time.Minute
	lock := domainLock{slow: slow}
	lock.LockFor("store_command save_agent_runtime")
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		lock.LockFor("runtime_event")
		lock.Unlock()
	}()
	time.Sleep(150 * time.Millisecond)
	if lines := out.all(); len(lines) != 0 {
		t.Fatalf("logged while the lock was held: %q", lines)
	}
	lock.Unlock()
	<-waited
	eventuallyLogged := time.Now().Add(5 * time.Second)
	for len(out.all()) == 0 && time.Now().Before(eventuallyLogged) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	lines := out.all()
	if len(lines) != 1 {
		t.Fatalf("lines: %q", lines)
	}
	for _, want := range []string{
		`store_command save_agent_runtime held the domain lock \d+ms after waiting \S+`,
		`runtime_event held the domain lock \S+ after waiting \d+ms behind store_command save_agent_runtime`,
	} {
		if !regexp.MustCompile(want).MatchString(lines[0]) {
			t.Fatalf("%q does not match %q", lines[0], want)
		}
	}
}

// However many writes are slow, a line is written at most every ten seconds,
// naming the slowest and counting the others.
func TestSlowWriteLinesAreRateLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out slowLines
		slow := newSlowWrites()
		slow.write = out.add
		for i := range 300 {
			slow.note(time.Duration(i)*time.Second, "write %d", i)
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(time.Minute)
		lines := out.all()
		if len(lines) < 3 || len(lines) > 5 {
			t.Fatalf("%d lines in 30 seconds: %q", len(lines), lines)
		}
		last := lines[len(lines)-1]
		if !strings.Contains(last, "write 299; write 298; write 297; and ") {
			t.Fatalf("last line: %q", last)
		}
	})
}

// A slow transaction is named by the function that made it.
func TestASlowTransactionIsLogged(t *testing.T) {
	db, err := OpenDatabase(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var out slowLines
	db.slow.write, db.slow.threshold = out.add, 20*time.Millisecond
	if err := db.db.Update(func(*bolt.Tx) error { time.Sleep(30 * time.Millisecond); return nil }); err != nil {
		t.Fatal(err)
	}
	db.slow.flush()
	lines := out.all()
	if len(lines) != 1 || !regexp.MustCompile(`the transaction of TestASlowTransactionIsLogged waited \S+, ran \d+ms and committed in \S+$`).MatchString(lines[0]) {
		t.Fatalf("lines: %q", lines)
	}
}

// Ordinary commands log nothing, and what a slow one stored never shows.
func TestStoreCommandsLogTheirOperationOnly(t *testing.T) {
	server, err := NewServer(t.TempDir(), filepath.Join(testutil.ShortTempDir(t), "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	var out slowLines
	server.database.slow.write = out.add
	command := func() {
		t.Helper()
		revision := uint64(0)
		payload := json.RawMessage(`{"secret":"never logged"}`)
		request, _ := json.Marshal(StoreCommandRequest{Command: StoreCommand{ID: "command", ProtocolVersion: ProtocolVersion, Operation: StoreItemDelete, ItemID: importTestID, ExpectedRevision: &revision, PayloadDigest: StorePayloadDigest(payload)}, Payload: payload})
		// Refused or not, it takes the lock.
		_, _ = server.dispatch(t.Context(), Request{ID: "request", ProtocolVersion: ProtocolVersion, SchemaVersion: SchemaVersion, Method: MethodStoreCommand, Payload: request}, AccessOperator)
	}
	command()
	server.database.slow.flush()
	if lines := out.all(); len(lines) != 0 {
		t.Fatalf("ordinary operation logged %q", lines)
	}
	server.database.slow.threshold = 0
	command()
	server.database.slow.flush()
	line := strings.Join(out.all(), "\n")
	if !strings.Contains(line, MethodStoreCommand+" "+StoreItemDelete+" held the domain lock") || strings.Contains(line, "never logged") {
		t.Fatalf("line: %q", line)
	}
}
