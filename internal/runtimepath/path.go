package runtimepath

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
)

// SocketPath resolves the shared host/observer address, including the short
// fallback for a path the system cannot bind. An empty namespace is used only by standalone native stores.
func SocketPath(namespace, itemDir, itemID, runtimeID string, event bool) string {
	relative := ControlSocket(itemID, runtimeID)
	name := "control.sock"
	if event {
		relative = EventSocket(itemID, runtimeID)
		name = "events.sock"
	}
	if namespace == "" {
		namespace = itemDir
		return PortableSocketPath(runtime.GOOS, filepath.Join(itemDir, "agent", name), namespace, relative)
	}
	return PortableSocketPath(runtime.GOOS, filepath.Join(namespace, filepath.FromSlash(relative)), namespace, relative)
}

// SocketPathFits reports whether goos can bind and dial a Unix socket at
// path: Darwin limits an address to 104 bytes, Linux to 108, both with its
// ending zero byte.
func SocketPathFits(goos, path string) bool {
	if goos == "darwin" {
		return len(path) < 100
	}
	return len(path) < 108
}

func PortableSocketPath(goos, candidate, namespace, relative string) string {
	if SocketPathFits(goos, candidate) {
		return candidate
	}
	digest := sha256.Sum256([]byte(filepath.Clean(namespace)))
	key := fmt.Sprintf("%x", digest[:6])
	return filepath.Join("/tmp", fmt.Sprintf("wi-%d", os.Getuid()), "runtime", key, filepath.FromSlash(relative))
}

func ControlItemDir(itemID string) string {
	digest := sha256.Sum256([]byte(itemID))
	return path.Join("agents", hex.EncodeToString(digest[:6]))
}

func ControlSocket(itemID, runtimeID string) string {
	digest := sha256.Sum256([]byte(runtimeID))
	return path.Join(ControlItemDir(itemID), hex.EncodeToString(digest[:8])+".sock")
}

func EventSocket(itemID, runtimeID string) string {
	digest := sha256.Sum256([]byte(runtimeID))
	return path.Join(ControlItemDir(itemID), hex.EncodeToString(digest[:8])+"-events.sock")
}

// Credential is where a runtime's item credential is written, beside its log.
func Credential(itemID, runtimeID string) string {
	return path.Join("items", itemID, "runtimes", runtimeID, "credential")
}

func DiagnosticLog(itemID, runtimeID string) string {
	return path.Join("items", itemID, "runtimes", runtimeID, "runtime.log")
}

// CheckCommand is the wi command the placement doctor runs in a slot in
// place of a TUI agent's driver: in the agent's private tmux, it opens a
// runtime log the way drivers do and writes CheckLine to it.
const CheckCommand = "internal-runtime-check"

// CheckLine is what CheckCommand writes to its log.
const CheckLine = "wi runtime check: terminal and log"
