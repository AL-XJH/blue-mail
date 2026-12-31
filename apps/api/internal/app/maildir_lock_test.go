package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestMaildirMessageLockCanceledWaiter(t *testing.T) {
	a := &App{}
	const id = "busy"
	unlock := sync.OnceFunc(a.lockMaildirMessage(id))
	defer unlock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := make(chan error, 1)
	go func() {
		release, err := a.lockMaildirMessageContext(ctx, id)
		if err == nil {
			release()
		}
		canceled <- err
	}()
	waitForMaildirLockWaiters(t, a, id, 1)
	finished := make(chan struct{})
	go func() {
		a.lockMaildirMessage(id)()
		close(finished)
	}()
	waitForMaildirLockWaiters(t, a, id, 2)
	cancel()
	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not observe cancellation")
	}
	a.maildirMessageLocksMu.Lock()
	entry := a.maildirMessageLocks[id]
	if entry == nil || entry.refs != 2 || len(entry.ready) != 0 {
		t.Error("canceling one waiter changed ownership of the message lock")
	}
	a.maildirMessageLocksMu.Unlock()
	unlock()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("remaining waiter did not acquire the released lock")
	}
	if len(a.maildirMessageLocks) != 0 {
		t.Fatal("unused lock retained after cancellation")
	}
}
