package coordinator

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A daemon busy before it can answer says why in a file of its state
// directory, which it keeps touching: clients waiting for it show the text
// and wait on. A file no longer touched is a dead daemon's.
const (
	startupNoticeFile    = "daemon-starting"
	startupNoticeRefresh = time.Second
	startupNoticeStale   = 5 * time.Second
)

// StartupNotice is what the daemon starting for this state directory says it
// is doing, or "".
func StartupNotice(stateRoot string) string {
	path := filepath.Join(stateRoot, startupNoticeFile)
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) > startupNoticeStale {
		return ""
	}
	text, _ := os.ReadFile(path)
	return strings.TrimSpace(string(text))
}

// announceStartup writes a notice until the returned function is called. The
// notice is a courtesy: failing to write it changes nothing else.
func announceStartup(stateRoot, text string) (done func()) {
	path := filepath.Join(stateRoot, startupNoticeFile)
	_ = os.MkdirAll(stateRoot, 0o700)
	_ = os.WriteFile(path, []byte(text+"\n"), 0o600)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(startupNoticeRefresh)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				_ = os.Remove(path)
				return
			case now := <-ticker.C:
				_ = os.Chtimes(path, now, now)
			}
		}
	}()
	return func() { close(stop); <-stopped }
}
