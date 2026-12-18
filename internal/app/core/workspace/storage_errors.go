package workspace

import (
	"errors"
	"fmt"
	"strings"
	"syscall"

	"github.com/regb/workitem/internal/model"
)

// DiskNote says the host disk is nearly full, or "" while it has space.
// The daemon's disk monitor supplies it: an operation that fails while
// space is low says so, whatever its own error was.
type DiskNote func() string

// WithDiskNote supplies the host disk's state for failed operations.
func (s *Service) WithDiskNote(note DiskNote) *Service { s.diskNote = note; return s }

// SlotStorageError is a slot operation that failed because a filesystem
// the slot writes to is full or read-only. A full host disk causes both:
// a VM or container whose disk image is a sparse file on the host gets I/O
// errors, and its filesystem then remounts itself read-only.
type SlotStorageError struct {
	Slot     string
	ReadOnly bool
	// Disk is the monitor's note when the host disk is low at the time.
	Disk string
	Err  error
}

func (e *SlotStorageError) Error() string {
	var b strings.Builder
	if e.Disk != "" {
		b.WriteString(e.Disk + "; ")
	}
	if e.ReadOnly {
		fmt.Fprintf(&b, "slot %s has a read-only filesystem (%v): a full host disk is the likely cause, as a VM's or container's filesystem remounts itself read-only after write errors; free space on the host, then destroy the slot (wi workspace release --destroy) so the next claim gets a new one", e.Slot, e.Err)
	} else {
		fmt.Fprintf(&b, "slot %s ran out of space (%v): free space on the host disk or in the slot driver's storage, then retry", e.Slot, e.Err)
	}
	return b.String()
}
func (e *SlotStorageError) Unwrap() error { return e.Err }

// DiskFullError is an operation that failed while the host disk was
// nearly full.
type DiskFullError struct {
	Disk string
	Err  error
}

func (e *DiskFullError) Error() string { return e.Disk + "; " + e.Err.Error() }
func (e *DiskFullError) Unwrap() error { return e.Err }

// storageFailure classifies err: no space left, a read-only filesystem, or
// neither. A driver's errors cross its protocol as text, so the text is
// matched as well as the error numbers.
func storageFailure(err error) (full, readOnly bool) {
	if err == nil {
		return false, false
	}
	if errors.Is(err, syscall.EROFS) {
		return false, true
	}
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return true, false
	}
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "read-only file system"):
		return false, true
	case strings.Contains(text, "no space left on device"), strings.Contains(text, "disk quota exceeded"):
		return true, false
	}
	return false, false
}

// slotStorageError maps err of an operation on slot to a SlotStorageError
// when a full or read-only filesystem caused it, and returns it unchanged
// otherwise.
func slotStorageError(slot string, err error) error {
	full, readOnly := storageFailure(err)
	if !full && !readOnly || slot == "" {
		return err
	}
	var already *SlotStorageError
	if errors.As(err, &already) {
		return err
	}
	return &SlotStorageError{Slot: slot, ReadOnly: readOnly, Err: err}
}

// slotName names a claim's slot for errors: its driver slot, or its worktree.
func slotName(m model.Manifest) string {
	c := m.Checkout.Claim
	if c == nil {
		return ""
	}
	if c.Placement != nil && c.Placement.SlotID != "" && c.Placement.Driver != "host" {
		return c.Placement.SlotID
	}
	return c.Slot
}

// explainFailure names a full or read-only filesystem behind a failed
// claim, release or slot operation of m, and says when the host disk is
// nearly full.
func (s *Service) explainFailure(m model.Manifest, err error) error {
	if err == nil {
		return nil
	}
	err = slotStorageError(slotName(m), err)
	if s.diskNote == nil {
		return err
	}
	var noted *DiskFullError
	if errors.As(err, &noted) {
		return err
	}
	var storage *SlotStorageError
	if errors.As(err, &storage) && storage.Disk != "" {
		return err
	}
	note := s.diskNote()
	if note == "" {
		return err
	}
	if storage != nil {
		storage.Disk = note
		return err
	}
	return &DiskFullError{Disk: note, Err: err}
}
