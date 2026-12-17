package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/regb/workitem/internal/nofollow"
)

// threadsDir is the directory beside the locator with the token usage of
// the conversation's child threads, one file per thread.
const threadsDir = "threads"

const (
	// threadsInterval is how often a running agent's child threads are read.
	threadsInterval = 5 * time.Second
	// maxThreads bounds the child threads one runtime reads.
	maxThreads = 1024
)

var rolloutThread = regexp.MustCompile(`^rollout-.*-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$`)

// threads copies the token usage of child threads (subagents, reviews),
// which Codex writes in rollouts of their own, out of the runtime's overlay
// home before it is removed. Only their token_usage_record lines are kept:
// their content is not part of the conversation.
type threads struct {
	// sessions is the overlay's sessions directory, main the conversation's
	// own rollout in it, and dir the conversation directory.
	sessions, main, dir string
	read                map[string]int64
	last                time.Time
}

func newThreads(sessions, main, dir string) *threads {
	return &threads{sessions: sessions, main: main, dir: dir, read: map[string]int64{}}
}

// sync copies the usage written since the last sync; unless forced, at most
// once per interval.
func (t *threads) sync(force bool) error {
	if t == nil || !force && time.Since(t.last) < threadsInterval {
		return nil
	}
	t.last = time.Now()
	var failures []error
	count := 0
	err := filepath.WalkDir(t.sessions, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		match := rolloutThread.FindStringSubmatch(entry.Name())
		if path == t.main || match == nil || !entry.Type().IsRegular() {
			return nil
		}
		if count++; count > maxThreads {
			return fs.SkipAll
		}
		if err := t.copy(path, match[1]); err != nil {
			failures = append(failures, err)
		}
		return nil
	})
	return errors.Join(append(failures, err)...)
}

// copy appends one thread's new usage lines to its file. A child forked from
// its parent starts with the parent's history, whose records name the
// parent: only the thread's own count.
func (t *threads) copy(path, thread string) error {
	info, err := os.Stat(path)
	if err != nil || info.Size() <= t.read[path] {
		return err
	}
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	if _, err := in.Seek(t.read[path], io.SeekStart); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(in, info.Size()-t.read[path]))
	if err != nil {
		return err
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	var out []byte
	for line := range bytes.Lines(data[:end]) {
		if !bytes.Contains(line, []byte(`"token_usage_record"`)) {
			continue
		}
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				ThreadID string `json:"thread_id"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &record) == nil && record.Type == "token_usage_record" && record.Payload.ThreadID == thread {
			out = append(out, line...)
		}
	}
	if len(out) > 0 {
		dir := filepath.Join(t.dir, threadsDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		file, err := nofollow.OpenFile(t.dir, filepath.Join(dir, thread+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		_, err = file.Write(out)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	t.read[path] += int64(end)
	return nil
}
