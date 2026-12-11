package codex

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/regb/workitem/internal/nofollow"
)

// mirror keeps the locator a copy of the rollout Codex writes in the
// runtime's overlay home: it appends each complete line Codex adds. The
// locator is the conversation's durable record; the rollout is restored
// from it by each runtime.
type mirror struct {
	rollout string
	locator string
	out     *os.File
	// copied is how much of the rollout the locator holds.
	copied int64
}

// restoreRollout puts the conversation's rollout where Codex finds it in
// the overlay, from the locator, and returns the mirror that keeps the
// locator up to date. A last line without its newline, which a runtime
// stopped while writing, is dropped from both.
func restoreRollout(locator, rollout string) (*mirror, error) {
	dir := filepath.Dir(locator)
	in, err := nofollow.Open(dir, locator)
	if err != nil {
		return nil, fmt.Errorf("read the Codex conversation: %w", err)
	}
	data, err := io.ReadAll(in)
	in.Close()
	if err != nil {
		return nil, err
	}
	complete := data[:bytes.LastIndexByte(data, '\n')+1]
	if len(complete) != len(data) {
		if err := replaceFile(dir, filepath.Base(locator), complete); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(rollout, complete, 0o600); err != nil {
		return nil, err
	}
	m := &mirror{rollout: rollout, locator: locator, copied: int64(len(complete))}
	if err := m.open(0); err != nil {
		return nil, err
	}
	return m, nil
}

// newMirror starts the locator of a new thread, whose rollout Codex just
// wrote.
func newMirror(locator, rollout string) (*mirror, error) {
	m := &mirror{rollout: rollout, locator: locator}
	// wi creates the locator empty; a conversation is never overwritten.
	if err := m.open(os.O_CREATE); err != nil {
		return nil, err
	}
	if info, err := m.out.Stat(); err != nil || info.Size() != 0 {
		m.close()
		if err == nil {
			err = fmt.Errorf("the Codex conversation already has a thread")
		}
		return nil, err
	}
	return m, m.sync()
}

func (m *mirror) open(flag int) error {
	out, err := nofollow.OpenFile(filepath.Dir(m.locator), m.locator, os.O_WRONLY|os.O_APPEND|flag, 0o600)
	if err != nil {
		return fmt.Errorf("open the Codex conversation: %w", err)
	}
	m.out = out
	return nil
}

// sync appends the complete lines Codex wrote since the last sync. A
// rollout that shrank was rewritten, and replaces the locator whole.
func (m *mirror) sync() error {
	if m == nil || m.out == nil {
		return nil
	}
	in, err := os.Open(m.rollout)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if info.Size() < m.copied {
		data, err := io.ReadAll(in)
		if err != nil {
			return err
		}
		complete := data[:bytes.LastIndexByte(data, '\n')+1]
		m.out.Close()
		m.out = nil
		if err := replaceFile(filepath.Dir(m.locator), filepath.Base(m.locator), complete); err != nil {
			return err
		}
		m.copied = int64(len(complete))
		return m.open(0)
	}
	if info.Size() == m.copied {
		return nil
	}
	data := make([]byte, info.Size()-m.copied)
	n, err := in.ReadAt(data, m.copied)
	if err != nil && err != io.EOF {
		return err
	}
	data = data[:n]
	end := bytes.LastIndexByte(data, '\n') + 1
	if end == 0 {
		return nil
	}
	if _, err := m.out.Write(data[:end]); err != nil {
		return err
	}
	m.copied += int64(end)
	return nil
}

// flush syncs and makes the locator durable.
func (m *mirror) flush() error {
	if m == nil || m.out == nil {
		return nil
	}
	if err := m.sync(); err != nil {
		return err
	}
	return m.out.Sync()
}

func (m *mirror) close() error {
	if m == nil || m.out == nil {
		return nil
	}
	err := m.flush()
	if closeErr := m.out.Close(); err == nil {
		err = closeErr
	}
	m.out = nil
	return err
}
