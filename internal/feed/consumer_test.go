package feed

import (
	"context"
	"errors"
	"testing"
	"time"
)

// armClock reports when a wait arms its timer and never fires it.
type armClock chan time.Duration

func (c armClock) After(d time.Duration) <-chan time.Time {
	c <- d
	return nil
}

// The tool test sees only the client's side of a cancel; this pins that
// the wait itself ends with the context's error.
func TestCancelledNextReturnsTheContextError(t *testing.T) {
	clock := make(armClock, 1)
	c := NewConsumers(newStore(t), Scope{}, clock)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.Next(ctx, "c", Request{Wait: 10 * time.Second})
		done <- err
	}()
	<-clock
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled wait did not return")
	}
}
