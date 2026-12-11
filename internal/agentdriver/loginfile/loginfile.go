// Package loginfile puts an account's login file where a driver's agent
// reads its own: a link to the shared file, for agents that lock it (Pi),
// or a copy, for those that do not (agy). The login file is a path the
// daemon names in the driver's launch environment (WI_ACCOUNT_LOGIN): a
// directory on the daemon's host, which an enclosed slot is granted or
// mounts at the same path.
package loginfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Variable is the launch environment variable that names the login file;
// it is agentdriver.AccountLoginVariable.
const Variable = "WI_ACCOUNT_LOGIN"

// MaxSize bounds a login file a driver copies.
const MaxSize = 64 << 10

// check confirms the login file is reachable and holds a login.
func check(login string) error {
	if !filepath.IsAbs(login) {
		return fmt.Errorf("the account's login file must be an absolute path")
	}
	if info, err := os.Stat(filepath.Dir(login)); err != nil || !info.IsDir() {
		return fmt.Errorf("the account's login directory is not reachable here: a container slot mounts only the login its item's account had when the slot was made; release the item's workspace and start it again")
	}
	info, err := os.Stat(login)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("the account has no login on this placement yet: run wi account login with --login")
	}
	return nil
}

// Link makes path a symbolic link to the login file, so that the agent
// reads, refreshes and locks the shared file. A file already at path that
// is not such a link is kept beside it, renamed, never removed.
func Link(login, path string) error {
	if err := check(login); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if target, err := os.Readlink(path); err == nil && target == login {
				return nil
			}
		} else if err := os.Rename(path, aside(path)); err != nil {
			return fmt.Errorf("keep the agent's own login file: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	temporary := path + ".wi-link-" + strconv.Itoa(os.Getpid())
	_ = os.Remove(temporary)
	if err := os.Symlink(login, temporary); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

// Copy writes the login file to path, unless path already holds a login
// keep says to keep, such as one with the same refresh token and a fresher
// access token. A link at path is replaced; a file is written atomically,
// private to its owner.
func Copy(login, path string, keep func(current, shared []byte) bool) error {
	if err := check(login); err != nil {
		return err
	}
	shared, err := readBounded(login)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && keep != nil {
		if current, err := readBounded(path); err == nil && keep(current, shared) {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".wi-")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(shared); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

func readBounded(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxSize {
		return nil, fmt.Errorf("the account's login file is larger than %d KiB", MaxSize>>10)
	}
	return data, nil
}

// aside is where a file Link replaces is kept.
func aside(path string) string {
	return path + ".wi-replaced-" + time.Now().UTC().Format("20060102T150405")
}
