// Package secrets keeps the values a person gives the daemon for agents'
// logins, such as a Claude setup-token, on the daemon's host: one file per
// secret, mode 0600, in a 0700 directory under the data root, each written
// whole by a rename. Nothing else of wi holds a value: not the database,
// its events, a profile, a claim or an API response. Placement profiles
// name secrets; an agent runtime reads their values when it starts and
// gives them only to the agent's environment.
package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
)

// MaxValueBytes bounds a secret's value: a token, not a file.
const MaxValueBytes = 16 << 10

// MaxSecrets bounds how many secrets an installation keeps.
const MaxSecrets = 256

// WarnAge is the age past which a secret is reported as old: setup-tokens
// last a year, so about eleven months leaves one to replace them.
const WarnAge = 335 * 24 * time.Hour

// ValidName checks a secret's name: lowercase letters, digits, '-' and '_',
// starting with a letter or digit, at most 64 characters. A name is never a
// path: it has no separator and no dot.
func ValidName(value string) error {
	if !model.ValidSecretName(value) {
		return apperr.Invalidf("secret name %q must be 1 to 64 lowercase letters, digits, '-' or '_', starting with a letter or digit", value)
	}
	return nil
}

// Info is what may be said of a secret: its name and when it was set.
type Info struct {
	Name  string
	SetAt time.Time
}

// Old reports a secret set more than WarnAge before now.
func (i Info) Old(now time.Time) bool { return now.Sub(i.SetAt) > WarnAge }

// Store keeps secrets in Dir.
type Store struct {
	Dir string
	Now func() time.Time
}

// New is the store of a data root.
func New(dataRoot string) *Store { return &Store{Dir: filepath.Join(dataRoot, "secrets")} }

type record struct {
	Value string    `json:"value"`
	SetAt time.Time `json:"set_at"`
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// ensureDir makes the store's directory, private to this user, and refuses
// one that is a link or not a directory.
func (s *Store) ensureDir() error {
	if s == nil || s.Dir == "" {
		return errors.New("the secret store is not configured")
	}
	if err := os.MkdirAll(filepath.Dir(s.Dir), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(s.Dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return s.checkDir()
}

func (s *Store) checkDir() error {
	info, err := os.Lstat(s.Dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("the secret store %s is not a directory", s.Dir)
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(s.Dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// cleanValue is the value as given on standard input, one trailing line
// end dropped.
func cleanValue(value []byte) (string, error) {
	text := string(value)
	text = strings.TrimSuffix(text, "\n")
	text = strings.TrimSuffix(text, "\r")
	if text == "" {
		return "", apperr.Invalidf("a secret's value cannot be empty")
	}
	if len(text) > MaxValueBytes {
		return "", apperr.Invalidf("a secret's value is at most %d bytes", MaxValueBytes)
	}
	if strings.ContainsRune(text, 0) {
		return "", apperr.Invalidf("a secret's value cannot contain NUL")
	}
	return text, nil
}

// Set stores value under name, replacing any value it had, and records
// when.
func (s *Store) Set(secret string, value []byte) (Info, error) {
	if err := ValidName(secret); err != nil {
		return Info{}, err
	}
	text, err := cleanValue(value)
	if err != nil {
		return Info{}, err
	}
	if err := s.ensureDir(); err != nil {
		return Info{}, err
	}
	if _, err := os.Lstat(filepath.Join(s.Dir, secret)); errors.Is(err, fs.ErrNotExist) {
		existing, err := s.List()
		if err != nil {
			return Info{}, err
		}
		if len(existing) >= MaxSecrets {
			return Info{}, apperr.Exhaustedf("an installation keeps at most %d secrets", MaxSecrets)
		}
	}
	at := s.now()
	data, err := json.Marshal(record{Value: text, SetAt: at})
	if err != nil {
		return Info{}, err
	}
	if err := writeFile(s.Dir, secret, data); err != nil {
		return Info{}, err
	}
	return Info{Name: secret, SetAt: at}, nil
}

// writeFile replaces dir/name with data, whole: it is written to a private
// temporary file, synced, then renamed.
func writeFile(dir, name string, data []byte) error {
	staged, err := os.CreateTemp(dir, ".staged-*")
	if err != nil {
		return err
	}
	path := staged.Name()
	defer os.Remove(path)
	if err := staged.Chmod(0o600); err != nil {
		staged.Close()
		return err
	}
	if _, err := staged.Write(data); err != nil {
		staged.Close()
		return err
	}
	if err := staged.Sync(); err != nil {
		staged.Close()
		return err
	}
	if err := staged.Close(); err != nil {
		return err
	}
	if err := os.Rename(path, filepath.Join(dir, name)); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// read reads one secret's record, refusing a link or a file that is not
// this user's private regular file.
func (s *Store) read(secret string) (record, error) {
	if err := ValidName(secret); err != nil {
		return record{}, err
	}
	if s == nil || s.Dir == "" {
		return record{}, errors.New("the secret store is not configured")
	}
	file, err := os.OpenFile(filepath.Join(s.Dir, secret), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return record{}, apperr.NotFoundf("secret %q is not set", secret)
		}
		return record{}, fmt.Errorf("read secret %q: %w", secret, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return record{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return record{}, fmt.Errorf("secret %q is not a private file: its mode is %v", secret, info.Mode())
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Getuid() {
		return record{}, fmt.Errorf("secret %q belongs to another user", secret)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxValueBytes*8))
	if err != nil {
		return record{}, fmt.Errorf("read secret %q: %w", secret, err)
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil || r.Value == "" {
		// The value is never part of the error.
		return record{}, fmt.Errorf("secret %q is malformed; set it again", secret)
	}
	return r, nil
}

// Info says when a secret was set, or fails with NotFound.
func (s *Store) Info(secret string) (Info, error) {
	r, err := s.read(secret)
	if err != nil {
		return Info{}, err
	}
	return Info{Name: secret, SetAt: r.SetAt}, nil
}

// List names the secrets set, by name.
func (s *Store) List() ([]Info, error) {
	if s == nil || s.Dir == "" {
		return nil, errors.New("the secret store is not configured")
	}
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []Info{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Info{}
	for _, entry := range entries {
		if ValidName(entry.Name()) != nil {
			continue
		}
		info, err := s.Info(entry.Name())
		if err != nil {
			// A malformed file is listed, so that it can be set again or
			// deleted; it has no time.
			info = Info{Name: entry.Name()}
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b Info) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Delete removes a secret, or fails with NotFound.
func (s *Store) Delete(secret string) error {
	if err := ValidName(secret); err != nil {
		return err
	}
	if s == nil || s.Dir == "" {
		return errors.New("the secret store is not configured")
	}
	if err := os.Remove(filepath.Join(s.Dir, secret)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return apperr.NotFoundf("secret %q is not set", secret)
		}
		return err
	}
	return nil
}

// MissingError is a secret an environment variable maps to that is not
// set. It names both, never a value.
type MissingError struct {
	Variable, Secret string
}

func (e *MissingError) Error() string {
	return fmt.Sprintf("the placement maps %s to secret %q, which is not set: set it with wi secret set %s", e.Variable, e.Secret, e.Secret)
}

// Is makes a missing secret a failed precondition.
func (e *MissingError) Is(target error) bool { return target == apperr.Precondition }

// Check confirms that every secret mapping names is set, without reading
// more of them than it needs.
func (s *Store) Check(mapping map[string]string) error {
	for _, variable := range sortedKeys(mapping) {
		if _, err := s.read(mapping[variable]); err != nil {
			if errors.Is(err, apperr.NotFound) {
				return &MissingError{Variable: variable, Secret: mapping[variable]}
			}
			return fmt.Errorf("%s: %w", variable, err)
		}
	}
	return nil
}

// Resolve reads the values of mapping, environment variable to secret name.
// The result goes only into a process's environment.
func (s *Store) Resolve(mapping map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(mapping))
	for _, variable := range sortedKeys(mapping) {
		r, err := s.read(mapping[variable])
		if err != nil {
			if errors.Is(err, apperr.NotFound) {
				return nil, &MissingError{Variable: variable, Secret: mapping[variable]}
			}
			return nil, fmt.Errorf("%s: %w", variable, err)
		}
		out[variable] = r.Value
	}
	return out, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
