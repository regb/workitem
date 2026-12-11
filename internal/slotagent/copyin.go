package slotagent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/slotchannel"
)

// CopyIn writes the regular files under hostDir to slotDir, streamed, and
// skips those the slot already holds: the same size and the same end, as
// the mirror compares them.
func (c *Client) CopyIn(ctx context.Context, hostDir, slotDir string) error {
	root, err := os.OpenRoot(hostDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	host, err := knownFiles(root)
	if err != nil {
		return err
	}
	if len(host) == 0 {
		return nil
	}
	slot, err := c.known(ctx, slotDir)
	if err != nil {
		return err
	}
	for name, file := range host {
		if slot[name] == file {
			continue
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		err = c.WriteFrom(ctx, path.Join(slotDir, filepath.ToSlash(name)), f)
		_ = f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// known asks what the slot holds under dir. What it answers only decides
// what is copied again.
func (c *Client) known(ctx context.Context, dir string) (map[string]mirrorFile, error) {
	stream, err := c.session.Open(KindKnown, dir)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()
	if err := stream.CloseWrite(); err != nil {
		return nil, err
	}
	var known map[string]mirrorFile
	if err := readLine(bufio.NewReader(stream), maxRequest, &known); err != nil {
		return nil, fmt.Errorf("list %s in the slot: %w", dir, err)
	}
	return known, nil
}

// serveKnown runs in the slot: it answers what the directory holds, empty
// when there is none.
func serveKnown(stream *slotchannel.Stream) {
	defer stream.Close()
	known := map[string]mirrorFile{}
	if root, err := os.OpenRoot(stream.Target); err == nil {
		if found, err := knownFiles(root); err == nil {
			known = found
		}
		_ = root.Close()
	}
	_ = writeLine(stream, known)
	_ = stream.CloseWrite()
	_, _ = io.Copy(io.Discard, stream)
}

// answerLine is an error as a one-line answer.
func answerLine(err error) string {
	if err == nil {
		return "ok"
	}
	return strings.ReplaceAll(err.Error(), "\n", " ")
}
