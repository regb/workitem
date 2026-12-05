package git

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Clone slots depend on the store's Git refusing objects that fail its
// checks when it accepts an export. FetchSlotExport asks for them explicitly
// (index-pack --strict), but whether this Git honours that is a property of
// the installed Git, so it is probed: once per Git executable, by building a
// store and two exports in a temporary directory, one valid and one carrying
// a tree with a ".." entry. The valid one must be accepted and the bad one
// refused, with the store's objects unchanged.

var exportProbes sync.Map // executable -> *exportProbe

type exportProbe struct {
	once sync.Once
	err  error
}

// CheckExportObjectChecks reports whether this Git checks the objects of a
// slot export as clone slots require. The result is cached per executable.
func (c Client) CheckExportObjectChecks(ctx context.Context) error {
	value, _ := exportProbes.LoadOrStore(c.Executable(), &exportProbe{})
	probe := value.(*exportProbe)
	probe.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		probe.err = c.probeExportObjectChecks(ctx)
		if probe.err != nil {
			probe.err = fmt.Errorf("the store's Git (%s) does not refuse a slot export carrying a bad object; clone slots need a Git that checks objects on index-pack --strict: %w", c.Executable(), probe.err)
		}
	})
	return probe.err
}

func (c Client) probeExportObjectChecks(ctx context.Context) error {
	root, err := os.MkdirTemp("", "wi-export-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	slot := filepath.Join(root, "slot")
	store := filepath.Join(root, "store.git")
	run := func(dir string, stdin []byte, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, c.Executable(), append([]string{"-C", dir, "-c", "core.hooksPath=" + os.DevNull}, args...)...)
		cmd.Env = append(repositoryEnvironment(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_AUTHOR_NAME=wi", "GIT_AUTHOR_EMAIL=wi@localhost", "GIT_COMMITTER_NAME=wi", "GIT_COMMITTER_EMAIL=wi@localhost")
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		var out, stderr limitedReviewBuffer
		out.limit, stderr.limit = 1<<20, 64<<10
		cmd.Stdout, cmd.Stderr = &out, &stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(out.String()), nil
	}
	if _, err := run(root, nil, "init", "-q", "--template=", slot); err != nil {
		return err
	}
	blob, err := run(slot, []byte("probe\n"), "hash-object", "-w", "--stdin")
	if err != nil {
		return err
	}
	good, err := run(slot, []byte("100644 probe.txt\x00"+string(mustDecodeHex(blob))), "hash-object", "-t", "tree", "-w", "--stdin")
	if err != nil {
		return err
	}
	base, err := run(slot, []byte("base"), "commit-tree", good)
	if err != nil {
		return err
	}
	if _, err := run(slot, nil, "update-ref", "refs/heads/main", base); err != nil {
		return err
	}
	if _, err := run(root, nil, "clone", "-q", "--bare", "--no-local", "--template=", slot, store); err != nil {
		return err
	}
	export := func(tree, name string) (string, error) {
		snapshot, err := run(slot, []byte("snapshot"), "commit-tree", tree, "-p", base)
		if err != nil {
			return "", err
		}
		if _, err := run(slot, nil, "update-ref", ExportSnapshotRef, snapshot); err != nil {
			return "", err
		}
		path := filepath.Join(root, name)
		_, err = run(slot, nil, "bundle", "create", "-q", path, ExportSnapshotRef, "^"+base)
		return path, err
	}
	refs := SlotNamespace("probe", 1)
	other, err := run(slot, []byte("other\n"), "hash-object", "-w", "--stdin")
	if err != nil {
		return err
	}
	valid, err := run(slot, []byte("100644 probe.txt\x00"+string(mustDecodeHex(other))), "hash-object", "-t", "tree", "-w", "--stdin")
	if err != nil {
		return err
	}
	path, err := export(valid, "valid.bundle")
	if err != nil {
		return err
	}
	if _, err := c.FetchSlotExport(ctx, store, path, refs); err != nil {
		return fmt.Errorf("a valid export was refused: %w", err)
	}
	bad, err := run(slot, []byte("100644 ..\x00"+string(mustDecodeHex(blob))), "hash-object", "-t", "tree", "-w", "--literally", "--stdin")
	if err != nil {
		return err
	}
	if path, err = export(bad, "bad.bundle"); err != nil {
		return err
	}
	if _, err := c.FetchSlotExport(ctx, store, path, refs); err == nil {
		return fmt.Errorf("an export with a %q tree entry was accepted", "..")
	}
	if kind, _ := run(store, nil, "cat-file", "-t", bad); kind != "" {
		return fmt.Errorf("a refused export left its objects in the store")
	}
	return nil
}

func mustDecodeHex(s string) []byte {
	data, err := hex.DecodeString(s)
	if err != nil {
		return nil
	}
	return data
}
