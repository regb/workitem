package app

import (
	"context"
	"sync"
	"time"
)

// BackgroundTasks runs daemon work that no request or job owns, such as the
// refresh of other items' clone slots after an export. Each task runs under
// the tasks' context, which Close cancels; Close then waits for every task,
// so none outlives the daemon.
type BackgroundTasks struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	closed bool
	done   sync.WaitGroup
}

func NewBackgroundTasks(parent context.Context) *BackgroundTasks {
	ctx, cancel := context.WithCancel(parent)
	return &BackgroundTasks{ctx: ctx, cancel: cancel}
}

// Go starts fn with a context that ends after timeout or at Close. It
// reports false, without running fn, once the tasks are closed.
func (t *BackgroundTasks) Go(timeout time.Duration, fn func(context.Context)) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.ctx.Err() != nil {
		return false
	}
	t.done.Add(1)
	go func() {
		defer t.done.Done()
		ctx, cancel := context.WithTimeout(t.ctx, timeout)
		defer cancel()
		fn(ctx)
	}()
	return true
}

// Close refuses new tasks, cancels running ones and waits for them.
func (t *BackgroundTasks) Close() {
	t.mu.Lock()
	t.closed = true
	t.cancel()
	t.mu.Unlock()
	t.done.Wait()
}

// cloneRefreshTimeout bounds the refreshes that follow one export.
const cloneRefreshTimeout = 5 * time.Minute

// inBackground runs fn as a tracked task. Without a task set, as in tests
// that build an App directly, it runs fn now, detached from ctx's
// cancellation and bounded by timeout.
func (a *App) inBackground(ctx context.Context, timeout time.Duration, fn func(context.Context)) {
	if a.Background != nil {
		a.Background.Go(timeout, fn)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	fn(ctx)
}
