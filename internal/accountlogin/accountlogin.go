// Package accountlogin keeps the login file of an account's login
// credential: the driver's own login file (Pi's auth.json, agy's token
// file) in a directory wi keeps on the daemon's host, which every agent of
// the placement shares. wi writes it only when a person logs the account
// in; agents refresh it in place, under the driver's own lock.
package accountlogin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/apperr"
)

// MaxSize bounds a login file.
const MaxSize = 64 << 10

// lockStale is when a lock directory is another process's that died: Pi's
// proper-lockfile refreshes its lock's time every half of it.
const lockStale = 30 * time.Second

// Check confirms that content is a login file the provider's driver reads,
// holding the provider's login. It never says what the content holds.
func Check(support agentdriver.AccountSupport, content []byte) error {
	if len(content) == 0 {
		return apperr.Invalidf("the login file is empty")
	}
	if len(content) > MaxSize {
		return apperr.Invalidf("a login file is at most %d KiB", MaxSize>>10)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(content, &object); err != nil || object == nil {
		return apperr.Invalidf("the login file is not a JSON object")
	}
	switch {
	case support.LoginProvider != "":
		// Pi's auth.json: logins by Pi provider, each an object with a type.
		for provider, raw := range object {
			var entry struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &entry) != nil || (entry.Type != "oauth" && entry.Type != "api_key") {
				return apperr.Invalidf("the login file's entry %q is not a login", provider)
			}
		}
		var login struct {
			Type    string `json:"type"`
			Refresh string `json:"refresh"`
		}
		if raw, ok := object[support.LoginProvider]; !ok || json.Unmarshal(raw, &login) != nil || login.Type != "oauth" || login.Refresh == "" {
			return apperr.Invalidf("the login file holds no %s sign-in: sign in with %s", support.LoginProvider, commandText(support.LoginCommand))
		}
	case support.LoginFile == "antigravity-oauth-token":
		var file struct {
			Token struct {
				Refresh string `json:"refresh_token"`
			} `json:"token"`
		}
		if json.Unmarshal(content, &file) != nil || file.Token.Refresh == "" {
			return apperr.Invalidf("the login file holds no Antigravity sign-in")
		}
	}
	return nil
}

func commandText(command []string) string {
	if len(command) == 0 {
		return "the agent"
	}
	return fmt.Sprint(command)
}

// Write checks content and makes it the login file in dir, which it
// creates. It replaces the file atomically while holding the driver's lock
// directory (FILE.lock), so that no agent's refresh writes over it.
func Write(dir string, support agentdriver.AccountSupport, content []byte) error {
	if support.LoginFile == "" {
		return apperr.Invalidf("%s accounts have no login file", support.Provider)
	}
	if err := Check(support, content); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("prepare the login directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("prepare the login directory: %w", err)
	}
	path := filepath.Join(dir, support.LoginFile)
	unlock, err := lock(path)
	if err != nil {
		return err
	}
	defer unlock()
	temporary, err := os.CreateTemp(dir, "."+support.LoginFile+".wi-")
	if err != nil {
		return fmt.Errorf("write the login file: %w", err)
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(content); err != nil {
		temporary.Close()
		return fmt.Errorf("write the login file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return fmt.Errorf("write the login file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("write the login file: %w", err)
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("write the login file: %w", err)
	}
	return nil
}

// lock takes the lock directory proper-lockfile makes for path, waiting
// for a holder, and taking over one older than lockStale.
func lock(path string) (func(), error) {
	dir := path + ".lock"
	deadline := time.Now().Add(lockStale + 5*time.Second)
	for {
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			return func() { _ = os.Remove(dir) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("lock the login file: %w", err)
		}
		if info, statErr := os.Stat(dir); statErr == nil && time.Since(info.ModTime()) > lockStale {
			_ = os.Remove(dir)
			continue
		}
		if time.Now().After(deadline) {
			return nil, apperr.Preconditionf("the login file stays locked by an agent; try again")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Present reports whether dir holds a login file.
func Present(dir string, support agentdriver.AccountSupport) bool {
	info, err := os.Stat(filepath.Join(dir, support.LoginFile))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
