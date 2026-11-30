package feed

import (
	"context"
	"errors"
	"testing"
	"time"
)

// last_read moves on a fetch, a waited one included, and not on a health
// read.
func TestLastReadMovesOnAFetchOnly(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	s.now = func() time.Time { return at }
	c := NewConsumers(s, Scope{}, nowClock{})

	if _, err := c.Next(ctx, "c", Request{}); err != nil {
		t.Fatal(err)
	}
	want := at.Format(time.RFC3339)
	at = at.Add(time.Hour)
	h, err := c.Health(ctx, "c")
	if err != nil || h.LastRead != want {
		t.Fatalf("after a fetch: %q %v, want %q", h.LastRead, err, want)
	}
	if h, _ = c.Health(ctx, "c"); h.LastRead != want {
		t.Fatalf("a health read moved last_read to %q", h.LastRead)
	}
	if _, err := c.Next(ctx, "c", Request{Wait: time.Second}); err != nil {
		t.Fatal(err)
	}
	if h, _ = c.Health(ctx, "c"); h.LastRead != at.Format(time.RFC3339) {
		t.Fatalf("after a waited fetch: %q", h.LastRead)
	}
}

// A message that could not be buffered counts in dead_letters.
func TestDeadLetterRaisesTheHealthCount(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	c := NewConsumers(s, Scope{}, nowClock{})
	if err := s.DeadLetter(ctx, -1001, 7, errors.New("disk full")); err != nil {
		t.Fatal(err)
	}
	if h, err := c.Health(ctx, "c"); err != nil || h.DeadLetters != 1 {
		t.Fatalf("dead_letters %d %v, want 1", h.DeadLetters, err)
	}
}
