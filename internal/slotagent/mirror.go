package slotagent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/regb/workitem/internal/slotchannel"
)

// A mirror copies the files under a directory of the slot to a directory on
// the host as they grow: what the agent appends to its conversation reaches
// the host's canonical copy. A file is sent from where the host's copy ends;
// one the slot rewrote is sent whole again.
//
// On the mirror stream the host first writes a mirrorHello naming what it
// already has, then flush requests; the slot agent writes mirrorRecord
// lines, each followed by its data.

const (
	// mirrorTail is how much of a file's end the two sides compare to see
	// that the slot's file still continues the host's.
	mirrorTail = 256
	// mirrorChunk bounds one record's data.
	mirrorChunk = 32 << 10
	// MaxMirrorFile bounds one mirrored file on the host.
	MaxMirrorFile = 1 << 30
	// MaxMirrorTotal is the budget of a runtime's mirrors: what the
	// directories they write hold on the host, together.
	MaxMirrorTotal = 4 << 30
	// MaxMirrorFiles bounds how many files a mirror writes on the host.
	MaxMirrorFiles = 4096
	// maxMirrorDepth bounds a mirrored path's directories.
	maxMirrorDepth = 16
	// mirrorInterval is how often the slot agent looks for changes between
	// flushes.
	mirrorInterval = 300 * time.Millisecond
)

// mirrorFile is what one side has of a file: its size, and a digest of the
// mirrorTail bytes before that size.
type mirrorFile struct {
	Size int64  `json:"size"`
	Tail string `json:"tail,omitempty"`
}

type mirrorHello struct {
	Known map[string]mirrorFile `json:"known"`
	// Continue asks only for what continues a known file, or for files the
	// host does not know: never to replace one.
	Continue bool `json:"continue,omitempty"`
}

type mirrorRequest struct {
	Flush uint64 `json:"flush"`
}

type mirrorRecord struct {
	Path    string `json:"path,omitempty"`
	Offset  int64  `json:"offset"`
	Size    int    `json:"size"`
	Replace bool   `json:"replace,omitempty"`
	// Flushed answers a flush request: every change before it was sent.
	Flushed uint64 `json:"flushed,omitempty"`
}

// tailDigest digests the mirrorTail bytes of f before size.
func tailDigest(f io.ReaderAt, size int64) (string, error) {
	start := max(size-mirrorTail, 0)
	buffer := make([]byte, size-start)
	if _, err := f.ReadAt(buffer, start); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	sum := sha256.Sum256(buffer)
	return hex.EncodeToString(sum[:]), nil
}

// serveMirror runs in the slot.
func serveMirror(ctx context.Context, stream *slotchannel.Stream) {
	defer stream.Close()
	dir := stream.Target
	reader := bufio.NewReaderSize(stream, 64<<10)
	var hello mirrorHello
	if err := readLine(reader, maxRequest, &hello); err != nil {
		return
	}
	sent := map[string]mirrorFile{}
	for name, known := range hello.Known {
		sent[name] = known
	}
	flushes := make(chan uint64, 16)
	go func() {
		defer close(flushes)
		for {
			var request mirrorRequest
			if err := readLine(reader, 4096, &request); err != nil {
				return
			}
			flushes <- request.Flush
		}
	}()
	ticker := time.NewTicker(mirrorInterval)
	defer ticker.Stop()
	for {
		var flush uint64
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case n, ok := <-flushes:
			if !ok {
				return
			}
			flush = n
		}
		if err := sendChanges(dir, sent, hello.Continue, stream); err != nil {
			return
		}
		if flush != 0 {
			if err := writeLine(stream, mirrorRecord{Flushed: flush}); err != nil {
				return
			}
		}
	}
}

// sendChanges sends what grew or changed under dir since sent, and records
// it there.
func sendChanges(dir string, sent map[string]mirrorFile, continueOnly bool, w io.Writer) error {
	names := []string{}
	_ = filepath.WalkDir(dir, func(p string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil
		}
		if rel, err := filepath.Rel(dir, p); err == nil {
			names = append(names, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(names)
	for _, name := range names {
		if err := sendFile(dir, name, sent, continueOnly, w); err != nil {
			return err
		}
	}
	return nil
}

func sendFile(dir, name string, sent map[string]mirrorFile, continueOnly bool, w io.Writer) error {
	f, err := os.Open(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	size := info.Size()
	known, seen := sent[name]
	offset := known.Size
	replace := !seen
	if seen {
		if size < known.Size {
			replace = true
		} else if tail, err := tailDigest(f, known.Size); err != nil || tail != known.Tail {
			replace = true
		} else if size == known.Size {
			return nil
		}
	}
	if replace {
		if seen && continueOnly {
			return nil
		}
		offset = 0
	}
	first := true
	buffer := make([]byte, mirrorChunk)
	for offset < size || first {
		n, err := f.ReadAt(buffer[:min(int64(mirrorChunk), size-offset)], offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil
		}
		if err := writeLine(w, mirrorRecord{Path: name, Offset: offset, Size: n, Replace: replace && first}); err != nil {
			return err
		}
		if _, err := w.Write(buffer[:n]); err != nil {
			return err
		}
		offset += int64(n)
		first = false
		if n == 0 {
			break
		}
	}
	tail, err := tailDigest(f, offset)
	if err != nil {
		return nil
	}
	sent[name] = mirrorFile{Size: offset, Tail: tail}
	return nil
}

// Budget bounds what mirrors may hold on the host together: what their
// directories held when they started, and what they wrote since.
type Budget struct {
	mu    sync.Mutex
	left  int64
	limit int64
}

// NewBudget is a budget of limit bytes.
func NewBudget(limit int64) *Budget { return &Budget{left: limit, limit: limit} }

// spend takes n bytes from the budget, or refuses if it does not have them.
// A negative n gives bytes back. What the host held already is spent
// unconditionally.
func (b *Budget) spend(n int64, unconditional bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > 0 && !unconditional && n > b.left {
		return fmt.Errorf("mirrors would hold more than %d bytes on the host", b.limit)
	}
	b.left -= n
	return nil
}

// Mirror is the host's side of a mirror.
type Mirror struct {
	stream *slotchannel.Stream
	root   *os.Root
	budget *Budget
	// continueOnly refuses to replace a file the host has.
	continueOnly bool

	mu      sync.Mutex
	flushes map[uint64]chan error
	next    uint64
	err     error
	done    chan struct{}
}

// Mirror copies the slot's directory slotDir to hostDir on the host as it
// grows, starting from what hostDir already holds, within budget.
func (c *Client) Mirror(slotDir, hostDir string, budget *Budget) (*Mirror, error) {
	return c.mirror(slotDir, hostDir, budget, false)
}

// Collect brings hostDir what the slot's slotDir has beyond it: what
// continues the host's files, and files the host has not. It changes nothing
// the host holds. An agent whose host died left it there.
func (c *Client) Collect(ctx context.Context, slotDir, hostDir string) error {
	m, err := c.mirror(slotDir, hostDir, NewBudget(MaxMirrorTotal), true)
	if err != nil {
		return err
	}
	defer m.Close()
	return m.Flush(ctx)
}

func (c *Client) mirror(slotDir, hostDir string, budget *Budget, continueOnly bool) (*Mirror, error) {
	if err := os.MkdirAll(hostDir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(hostDir)
	if err != nil {
		return nil, err
	}
	known, err := knownFiles(root)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	var held int64
	for _, file := range known {
		held += file.Size
	}
	_ = budget.spend(held, true)
	stream, err := c.session.Open(KindMirror, slotDir)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	m := &Mirror{stream: stream, root: root, budget: budget, continueOnly: continueOnly, flushes: map[uint64]chan error{}, done: make(chan struct{})}
	if err := writeLine(stream, mirrorHello{Known: known, Continue: continueOnly}); err != nil {
		m.Close()
		return nil, err
	}
	go m.receive()
	return m, nil
}

// knownFiles describes what the host's directory holds.
func knownFiles(root *os.Root) (map[string]mirrorFile, error) {
	known := map[string]mirrorFile{}
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		tail, err := tailDigest(f, info.Size())
		if err != nil {
			return err
		}
		known[name] = mirrorFile{Size: info.Size(), Tail: tail}
		return nil
	})
	return known, err
}

// Flush waits until every change the slot had when asked has reached the
// host.
func (m *Mirror) Flush(ctx context.Context) error {
	m.mu.Lock()
	if m.err != nil {
		err := m.err
		m.mu.Unlock()
		return err
	}
	m.next++
	n := m.next
	answer := make(chan error, 1)
	m.flushes[n] = answer
	m.mu.Unlock()
	if err := writeLine(m.stream, mirrorRequest{Flush: n}); err != nil {
		return err
	}
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Err is why the mirror stopped, once it has.
func (m *Mirror) Err() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.err
}

// Close stops mirroring.
func (m *Mirror) Close() error {
	_ = m.stream.Close()
	<-m.done
	return nil
}

func (m *Mirror) receive() {
	reader := bufio.NewReaderSize(m.stream, 64<<10)
	written := map[string]bool{}
	err := func() error {
		for {
			var record mirrorRecord
			if err := readLine(reader, 4096, &record); err != nil {
				return err
			}
			if record.Flushed != 0 {
				m.mu.Lock()
				answer := m.flushes[record.Flushed]
				delete(m.flushes, record.Flushed)
				m.mu.Unlock()
				if answer != nil {
					answer <- nil
				}
				continue
			}
			if record.Size < 0 || record.Size > mirrorChunk {
				return fmt.Errorf("mirror record of %d bytes", record.Size)
			}
			data := make([]byte, record.Size)
			if _, err := io.ReadFull(reader, data); err != nil {
				return err
			}
			if err := m.apply(record, data, written); err != nil {
				return err
			}
		}
	}()
	if errors.Is(err, io.EOF) || errors.Is(err, slotchannel.ErrClosed) {
		err = slotchannel.ErrEnded
	}
	m.mu.Lock()
	m.err = err
	for n, answer := range m.flushes {
		answer <- err
		delete(m.flushes, n)
	}
	m.mu.Unlock()
	_ = m.root.Close()
	_ = m.stream.Close()
	close(m.done)
}

// validMirrorPath accepts a relative, slash-separated path of plain names.
func validMirrorPath(name string) bool {
	if name == "" || !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\\x00") {
		return false
	}
	return strings.Count(name, "/") < maxMirrorDepth
}

// apply writes one record under the host's directory, refusing what would
// leave it, replace something that is not a regular file, or grow past the
// bounds.
func (m *Mirror) apply(record mirrorRecord, data []byte, written map[string]bool) error {
	if !validMirrorPath(record.Path) {
		return fmt.Errorf("mirror path %q is not a plain relative path", record.Path)
	}
	if record.Offset < 0 || record.Offset+int64(len(data)) > MaxMirrorFile {
		return fmt.Errorf("mirror file %s would be larger than %d bytes", record.Path, MaxMirrorFile)
	}
	name := filepath.FromSlash(record.Path)
	if !written[record.Path] {
		if len(written) >= MaxMirrorFiles {
			return fmt.Errorf("mirror writes more than %d files", MaxMirrorFiles)
		}
		if err := mkdirAllRoot(m.root, path.Dir(record.Path)); err != nil {
			return err
		}
	}
	var held int64
	if info, err := m.root.Lstat(name); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("mirror path %s is not a regular file on the host", record.Path)
		}
		held = info.Size()
		if record.Replace && m.continueOnly {
			return fmt.Errorf("mirror would replace %s, which the host has", record.Path)
		}
	}
	flags := os.O_WRONLY | os.O_CREATE
	if record.Replace {
		if record.Offset != 0 {
			return fmt.Errorf("mirror replaces %s from offset %d", record.Path, record.Offset)
		}
		flags |= os.O_TRUNC
	}
	// What this record adds to the host: a replaced file gives back what
	// it held.
	growth := record.Offset + int64(len(data)) - held
	if record.Replace {
		growth = int64(len(data)) - held
	}
	if growth > 0 {
		if err := m.budget.spend(growth, false); err != nil {
			return err
		}
	}
	f, err := m.root.OpenFile(name, flags, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() != record.Offset {
		return fmt.Errorf("mirror continues %s at %d, but the host has %d bytes", record.Path, record.Offset, info.Size())
	}
	if _, err := f.WriteAt(data, record.Offset); err != nil {
		return err
	}
	if growth < 0 {
		_ = m.budget.spend(growth, true)
	}
	written[record.Path] = true
	return f.Close()
}

// mkdirAllRoot makes the directories of a slash-separated path under root.
func mkdirAllRoot(root *os.Root, dir string) error {
	if dir == "." || dir == "" {
		return nil
	}
	current := ""
	for _, part := range strings.Split(dir, "/") {
		current = path.Join(current, part)
		name := filepath.FromSlash(current)
		info, err := root.Lstat(name)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("mirror directory %s is not a directory on the host", current)
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := root.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}
