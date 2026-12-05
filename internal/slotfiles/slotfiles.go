// Package slotfiles is the file helper wi runs inside a slot whose checkout
// is not on the daemon's host, and its client. The helper reads and writes
// files of the checkout in its working directory with the same rooted,
// no-follow operations a host checkout uses, so a link in the slot leads
// nowhere outside the checkout, whatever the slot's kind. The daemon treats
// everything it answers as untrusted: replies are bounded and decoded
// strictly, and their errors only select among known kinds.
package slotfiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/regb/workitem/internal/workspacefiles"
)

// Command is the wi subcommand that runs the helper: `wi internal-slot-files OP`.
const Command = "internal-slot-files"

// Operations.
const (
	OpRead          = "read"
	OpDocument      = "document"
	OpSave          = "save"
	OpPut           = "put"
	OpAttachedMatch = "attached-match"
	OpRemove        = "remove-attached"
	OpSetupRead     = "setup-read"
	OpSetupWrite    = "setup-write"
	// OpPing answers PingReply: the placement doctor's proof that the helper
	// runs in a slot.
	OpPing = "ping"
)

// PingReply is the Type of OpPing's response.
const PingReply = "wi-slot-files"

// MaxRequest bounds what the helper reads; MaxResponse what the daemon reads.
const (
	MaxRequest  = 8 << 20
	MaxResponse = 32 << 20
)

const setupMarker = "wi-setup-claim"

type Request struct {
	Path    string `json:"path,omitempty"`
	Content []byte `json:"content,omitempty"`
	Text    string `json:"text,omitempty"`
	Digest  string `json:"digest,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
	Claim   string `json:"claim,omitempty"`
}

type Response struct {
	File      *workspacefiles.File `json:"file,omitempty"`
	Data      []byte               `json:"data,omitempty"`
	Type      string               `json:"type,omitempty"`
	Match     bool                 `json:"match,omitempty"`
	Claim     string               `json:"claim,omitempty"`
	Error     string               `json:"error,omitempty"`
	ErrorKind string               `json:"error_kind,omitempty"`
}

// Error kinds carried back to the daemon, which maps them to its own errors.
const (
	kindNotExist    = "not_exist"
	kindConflict    = "conflict"
	kindInvalidPath = "invalid_path"
	kindNotEditable = "not_editable"
	kindDocument    = "document"
)

// Main runs one operation in the current directory: a JSON request on stdin,
// a JSON response on stdout. Failures of the operation are in the response;
// a non-zero status means the helper itself failed.
func Main(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: wi "+Command+" OPERATION")
		return 2
	}
	data, err := io.ReadAll(io.LimitReader(stdin, MaxRequest+1))
	if err != nil || len(data) > MaxRequest {
		fmt.Fprintln(stderr, "slot file request is unreadable or too large")
		return 2
	}
	var req Request
	if len(bytes.TrimSpace(data)) > 0 {
		if err := decodeStrict(data, &req); err != nil {
			fmt.Fprintln(stderr, "slot file request:", err)
			return 2
		}
	}
	resp, err := run(ctx, args[0], req)
	if err != nil {
		resp = Response{Error: err.Error(), ErrorKind: kind(err)}
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func run(ctx context.Context, op string, req Request) (Response, error) {
	switch op {
	case OpRead:
		f, err := workspacefiles.Read(".", req.Path)
		return Response{File: &f}, err
	case OpDocument:
		data, kind, err := workspacefiles.ReadDocument(".", req.Path)
		return Response{Data: data, Type: kind}, err
	case OpSave:
		f, err := workspacefiles.Save(".", req.Path, req.Text, req.Digest)
		return Response{File: &f}, err
	case OpPut:
		return Response{}, workspacefiles.Put(ctx, ".", req.Path, req.Content, fs.FileMode(req.Mode))
	case OpAttachedMatch:
		match, err := attachedMatch(req.Path, req.Size, req.Digest)
		return Response{Match: match}, err
	case OpRemove:
		return Response{}, removeAttached(req.Path)
	case OpSetupRead:
		claim, err := readSetup()
		return Response{Claim: claim}, err
	case OpSetupWrite:
		return Response{}, writeSetup(req.Claim)
	case OpPing:
		return Response{Type: PingReply}, nil
	default:
		return Response{}, fmt.Errorf("unknown slot file operation %q", op)
	}
}

func kind(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return kindNotExist
	case errors.Is(err, workspacefiles.ErrConflict):
		return kindConflict
	case errors.Is(err, workspacefiles.ErrInvalidPath):
		return kindInvalidPath
	case errors.Is(err, workspacefiles.ErrNotEditable):
		return kindNotEditable
	case errors.Is(err, workspacefiles.ErrDocument):
		return kindDocument
	}
	return ""
}

func decodeStrict(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}

// attachedMatch reads the file without following links.
func attachedMatch(path string, size int64, digest string) (bool, error) {
	if err := workspacefiles.ValidPath(path); err != nil {
		return false, err
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return false, err
	}
	defer root.Close()
	info, err := root.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != size || size > workspacefiles.MaxUploadBytes*64 {
		return false, nil
	}
	data, mode, exists, err := workspacefiles.SnapshotFile(".", path, size)
	if err != nil || !exists || mode == "120000" {
		return false, err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == digest, nil
}

func removeAttached(path string) error {
	if err := workspacefiles.ValidPath(path); err != nil {
		return err
	}
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("attached copy %s is not a regular file", path)
	}
	if err := root.Remove(path); err != nil {
		return err
	}
	// Remove the directories the copy leaves empty.
	for dir := parentDir(path); dir != ""; dir = parentDir(dir) {
		if root.Remove(dir) != nil {
			break
		}
	}
	return nil
}

func parentDir(path string) string {
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return ""
	}
	return path[:i]
}

// The setup marker is in the clone's Git directory, which the agent can
// write: it only decides whether setup runs again in this slot.
func gitDir() (string, error) {
	root, err := os.OpenRoot(".")
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Lstat(".git")
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("checkout has no Git directory")
	}
	return ".git", nil
}

func readSetup() (string, error) {
	dir, err := gitDir()
	if err != nil {
		return "", err
	}
	data, _, exists, err := workspacefiles.SnapshotFile(dir, setupMarker, 4096)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", fs.ErrNotExist
	}
	return strings.TrimSpace(string(data)), nil
}

func writeSetup(claim string) error {
	if claim == "" || len(claim) > 128 || strings.ContainsAny(claim, "\n\r\x00") {
		return fmt.Errorf("invalid setup claim")
	}
	dir, err := gitDir()
	if err != nil {
		return err
	}
	return workspacefiles.Put(context.Background(), dir, setupMarker, []byte(claim), 0o600)
}

// Exec runs the helper in the slot's checkout with stdin and stdout.
type Exec func(ctx context.Context, argv []string, stdin io.Reader, stdout io.Writer) (int, error)

// Client calls the helper through a slot's Exec.
type Client struct {
	Helper []string
	Exec   Exec
}

// Call runs op and decodes its bounded reply. An error the helper reports is
// returned as the matching daemon-side error, never as the helper's text alone.
// Ping checks that the helper runs and answers as wi's helper.
func (c Client) Ping(ctx context.Context) error {
	resp, err := c.Call(ctx, OpPing, Request{})
	if err != nil {
		return err
	}
	if resp.Type != PingReply {
		return fmt.Errorf("slot file helper answered %q", resp.Type)
	}
	return nil
}

func (c Client) Call(ctx context.Context, op string, req Request) (Response, error) {
	if len(c.Helper) == 0 {
		return Response{}, fmt.Errorf("slot file helper is not configured")
	}
	data, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	out := &limitedBuffer{limit: MaxResponse}
	argv := append(append([]string(nil), c.Helper...), Command, op)
	code, err := c.Exec(ctx, argv, bytes.NewReader(data), out)
	if err != nil {
		return Response{}, err
	}
	if out.exceeded {
		return Response{}, fmt.Errorf("slot file helper reply exceeds %d bytes", MaxResponse)
	}
	if code != 0 {
		return Response{}, fmt.Errorf("slot file helper exited with status %d", code)
	}
	var resp Response
	if err := decodeStrict(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		return Response{}, fmt.Errorf("slot file helper reply: %w", err)
	}
	if resp.Error != "" {
		message := resp.Error
		if len(message) > 512 {
			message = message[:512]
		}
		switch resp.ErrorKind {
		case kindNotExist:
			return resp, fmt.Errorf("%s: %w", message, fs.ErrNotExist)
		case kindConflict:
			return resp, workspacefiles.ErrConflict
		case kindInvalidPath:
			return resp, fmt.Errorf("%w: %s", workspacefiles.ErrInvalidPath, message)
		case kindNotEditable:
			return resp, workspacefiles.ErrNotEditable
		case kindDocument:
			return resp, workspacefiles.ErrDocument
		}
		return resp, fmt.Errorf("slot file operation %s: %s", op, message)
	}
	return resp, nil
}

type limitedBuffer struct {
	bytes.Buffer
	limit    int
	exceeded bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		b.exceeded = true
		return 0, fmt.Errorf("output limit exceeded")
	}
	return b.Buffer.Write(p)
}
