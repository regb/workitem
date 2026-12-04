package workspace

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/regb/workitem/internal/workspacefiles"
	"golang.org/x/sys/unix"
)

// MaxUploadBytes allows repository configuration and certificates, not data.
const MaxUploadBytes = 4 << 20

// Put uploads a bounded regular file relative to the current checkout. Pinned
// directory descriptors reject symlinks, including a concurrent substitution.
// Atomic replacement also avoids writing through hard links to host files.
func (s *hostSlot) Put(ctx context.Context, path string, content []byte, mode fs.FileMode) error {
	if _, err := s.current(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(path) > 512 || strings.ContainsAny(path, "\n\r") {
		return fmt.Errorf("upload path must be at most 512 bytes and contain no newlines")
	}
	if err := workspacefiles.ValidPath(path); err != nil {
		return err
	}
	for _, part := range strings.Split(path, "/") {
		if strings.EqualFold(part, ".git") {
			return fmt.Errorf("uploads must stay outside Git metadata")
		}
	}
	if mode != 0o600 && mode != 0o644 && mode != 0o700 && mode != 0o755 {
		return fmt.Errorf("unsupported upload mode %v", mode)
	}
	if len(content) > MaxUploadBytes {
		return fmt.Errorf("upload exceeds %d bytes", MaxUploadBytes)
	}
	root, err := os.OpenRoot(s.Path())
	if err != nil {
		return err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { dir.Close() }()
	parts := strings.Split(path, "/")
	for _, part := range parts[:len(parts)-1] {
		if err := unix.Mkdirat(int(dir.Fd()), part, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
			return err
		}
		fd, err := unix.Openat(int(dir.Fd()), part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		dir.Close()
		dir = os.NewFile(uintptr(fd), part)
	}
	name := parts[len(parts)-1]
	var info unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), name, &info, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		if info.Mode&unix.S_IFMT != unix.S_IFREG {
			return fmt.Errorf("upload target is not a regular file")
		}
	} else if !errors.Is(err, unix.ENOENT) {
		return err
	}
	tmp := ".wi-put-" + rand.Text()
	fd, err := unix.Openat(int(dir.Fd()), tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(mode))
	if err != nil {
		return err
	}
	defer func() { _ = unix.Unlinkat(int(dir.Fd()), tmp, 0) }()
	file := os.NewFile(uintptr(fd), tmp)
	_, writeErr := file.Write(content)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr, ctx.Err()); err != nil {
		return err
	}
	return unix.Renameat(int(dir.Fd()), tmp, int(dir.Fd()), name)
}
