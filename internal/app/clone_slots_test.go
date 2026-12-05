package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	gitpkg "github.com/regb/workitem/internal/git"
)

// Git on an owned store is the configured executable, not "git" on PATH.
func TestStoreGitUsesTheConfiguredExecutable(t *testing.T) {
	a := &App{Git: gitpkg.New("/opt/custom/git")}
	if got := a.storeGit().Executable(); got != "/opt/custom/git" {
		t.Fatal(got)
	}
	if got := (&App{}).storeGit().Executable(); got != "git" {
		t.Fatal(got)
	}
}

// Background tasks end with Close: running ones are cancelled and waited
// for, later ones refused.
func TestBackgroundTasksCloseWaitsAndCancels(t *testing.T) {
	tasks := NewBackgroundTasks(context.Background())
	started := make(chan struct{})
	var finished atomic.Bool
	if !tasks.Go(time.Minute, func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond)
		finished.Store(true)
	}) {
		t.Fatal("refused before Close")
	}
	<-started
	tasks.Close()
	if !finished.Load() {
		t.Fatal("Close returned before its task finished")
	}
	if tasks.Go(time.Minute, func(context.Context) { t.Error("ran after Close") }) {
		t.Fatal("accepted after Close")
	}
}
