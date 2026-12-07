// Package nofollow opens files that a less trusted process may write without
// following the links it may plant there.
//
// A process in an enclosing slot is granted a few host paths to write: its
// conversation directory, its runtime log, its socket directory. It can
// replace any of them, or anything under a granted directory, with a
// symbolic link to a host file, or a hard link where its sandbox allows one.
// Trusted code that then opens such a path by name would read or append to
// that host file. Every open here walks the path one component at a time
// from a directory the less trusted process cannot replace (the anchor's
// parent), refusing a symbolic link at any component, and checks on the
// opened descriptor, not by a prior Lstat, that the file is a regular file
// owned by this process's user with a single link.
package nofollow

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrUnsafe reports a path that is a link, not a regular file, not owned by
// this user, or linked more than once.
var ErrUnsafe = errors.New("refusing unsafe path")

// Open opens name for reading. See OpenFile.
func Open(anchor, name string) (*os.File, error) {
	return OpenFile(anchor, name, os.O_RDONLY, 0)
}

// OpenFile opens name, which is anchor or a path under it. anchor's parent
// is opened as named; anchor itself and every component below it must not
// be a symbolic link. The opened file must be a regular file owned by this
// user with one link. A missing component fails with an error matching
// os.ErrNotExist, so callers can treat absence as before.
func OpenFile(anchor, name string, flag int, perm os.FileMode) (*os.File, error) {
	dir, last, err := walk(anchor, name)
	if err != nil {
		if denied(err) && filepath.Dir(filepath.Clean(name)) == filepath.Clean(anchor) {
			// A sandbox granting a process this file alone, such as a
			// driver its runtime log, refuses reading the directories
			// above it. Opened as named, the file is still refused when it
			// is a link, and checked like any other. The anchor cannot be
			// replaced in such a sandbox: the file is all it may write.
			return openRegular(unix.AT_FDCWD, filepath.Clean(name), filepath.Clean(name), flag, perm)
		}
		return nil, err
	}
	defer dir.Close()
	return openRegular(int(dir.Fd()), last, name, flag, perm)
}

// denied reports a refused open: a sandbox's, or the file system's.
func denied(err error) bool {
	return errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES)
}

// openRegular opens name in dir without following a link and checks the
// descriptor. O_TRUNC applies only once the file passed: a planted hard
// link to a host file must not be truncated before it is refused.
func openRegular(dir int, name, path string, flag int, perm os.FileMode) (*os.File, error) {
	truncate := flag&os.O_TRUNC != 0
	fd, err := openatFD(dir, name, flag&^os.O_TRUNC|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, uint32(perm.Perm()))
	if err != nil {
		return nil, pathError("open", path, err)
	}
	file := os.NewFile(uintptr(fd), path)
	if err := checkRegular(file, path); err != nil {
		file.Close()
		return nil, err
	}
	// O_NONBLOCK kept a planted FIFO from blocking the open; a regular file
	// does not need it.
	if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0); err == nil {
		_, _ = unix.FcntlInt(uintptr(fd), unix.F_SETFL, flags&^unix.O_NONBLOCK)
	}
	if truncate {
		if err := file.Truncate(0); err != nil {
			file.Close()
			return nil, err
		}
	}
	return file, nil
}

// ReadFile reads name whole, refusing more than limit bytes when limit is
// positive. See OpenFile.
func ReadFile(anchor, name string, limit int64) ([]byte, error) {
	file, err := Open(anchor, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if limit <= 0 {
		return io.ReadAll(file)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", name, limit)
	}
	return data, err
}

// Stat describes name, which must be a regular file. See OpenFile.
func Stat(anchor, name string) (os.FileInfo, error) {
	file, err := Open(anchor, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return file.Stat()
}

// OpenDir opens the directory name, anchor or a directory under it, with
// the same walk as OpenFile. The directory must be owned by this user.
func OpenDir(anchor, name string) (*os.File, error) {
	dir, last, err := walk(anchor, name)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := openat(dir, last, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, pathError("open", name, err)
	}
	file := os.NewFile(uintptr(fd), name)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		file.Close()
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != uint32(os.Geteuid()) {
		file.Close()
		return nil, fmt.Errorf("%w: %s is not a directory of this user", ErrUnsafe, name)
	}
	return file, nil
}

// OpenAt opens a regular file directly in the directory dir, as OpenFile
// opens its last component: for walks that list a directory once and open
// its entries.
func OpenAt(dir *os.File, name string, flag int, perm os.FileMode) (*os.File, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return nil, fmt.Errorf("%w: %q is not a plain name", ErrUnsafe, name)
	}
	return openRegular(int(dir.Fd()), name, filepath.Join(dir.Name(), name), flag, perm)
}

// ReadDir lists the directory name. See OpenDir.
func ReadDir(anchor, name string) ([]os.DirEntry, error) {
	dir, err := OpenDir(anchor, name)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.ReadDir(-1)
}

// walk opens anchor's parent as named and every directory from anchor down
// to name's parent without following links. It returns name's parent and
// name's last component.
func walk(anchor, name string) (*os.File, string, error) {
	anchor, name = filepath.Clean(anchor), filepath.Clean(name)
	if !filepath.IsAbs(anchor) || !filepath.IsAbs(name) || anchor == "/" {
		return nil, "", fmt.Errorf("%w: %s under %s", ErrUnsafe, name, anchor)
	}
	top := filepath.Dir(anchor)
	rel, err := filepath.Rel(top, name)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, "", fmt.Errorf("%w: %s is not under %s", ErrUnsafe, name, anchor)
	}
	fd, err := unix.Open(top, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", pathError("open", top, err)
	}
	dir := os.NewFile(uintptr(fd), top)
	parts := strings.Split(rel, string(filepath.Separator))
	for _, part := range parts[:len(parts)-1] {
		next, err := openat(dir, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		path := filepath.Join(dir.Name(), part)
		dir.Close()
		if err != nil {
			return nil, "", pathError("open", path, err)
		}
		dir = os.NewFile(uintptr(next), path)
	}
	return dir, parts[len(parts)-1], nil
}

func openat(dir *os.File, name string, flag int, perm uint32) (int, error) {
	return openatFD(int(dir.Fd()), name, flag, perm)
}

func openatFD(dir int, name string, flag int, perm uint32) (int, error) {
	for {
		fd, err := unix.Openat(dir, name, flag, perm)
		if err == unix.EINTR {
			continue
		}
		return fd, err
	}
}

func checkRegular(file *os.File, name string) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &st); err != nil {
		return err
	}
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return fmt.Errorf("%w: %s is not a regular file", ErrUnsafe, name)
	case st.Uid != uint32(os.Geteuid()):
		return fmt.Errorf("%w: %s is not owned by this user", ErrUnsafe, name)
	case st.Nlink != 1:
		return fmt.Errorf("%w: %s has %d links", ErrUnsafe, name, st.Nlink)
	}
	return nil
}

// pathError names a link as unsafe, and keeps absence recognizable.
func pathError(op, path string, err error) error {
	switch err {
	case unix.ELOOP, unix.EMLINK:
		return fmt.Errorf("%w: %s is a symbolic link", ErrUnsafe, path)
	case unix.ENOTDIR:
		// A link where a directory is expected, or a file: either way not
		// a directory to walk.
		return fmt.Errorf("%w: %s is not a directory", ErrUnsafe, path)
	}
	return &os.PathError{Op: op, Path: path, Err: err}
}

// LinkAt links oldname to newname, both plain names in dir, failing when
// newname exists: a file written under a temporary name is published
// without replacing one created meanwhile.
func LinkAt(dir *os.File, oldname, newname string) error {
	for _, name := range []string{oldname, newname} {
		if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
			return fmt.Errorf("%w: %q is not a plain name", ErrUnsafe, name)
		}
	}
	if err := unix.Linkat(int(dir.Fd()), oldname, int(dir.Fd()), newname, 0); err != nil {
		return &os.LinkError{Op: "link", Old: filepath.Join(dir.Name(), oldname), New: filepath.Join(dir.Name(), newname), Err: err}
	}
	return nil
}

// RemoveAt removes the plain name from dir, never what a link names.
func RemoveAt(dir *os.File, name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return fmt.Errorf("%w: %q is not a plain name", ErrUnsafe, name)
	}
	if err := unix.Unlinkat(int(dir.Fd()), name, 0); err != nil {
		return &os.PathError{Op: "remove", Path: filepath.Join(dir.Name(), name), Err: err}
	}
	return nil
}

// OpenLog opens a log for appending, creating it when missing. A runtime
// log is granted to an enclosing slot as a file, which the slot can replace
// with a link; its directory is the host's.
func OpenLog(path string) (*os.File, error) {
	return OpenFile(filepath.Dir(path), path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}
