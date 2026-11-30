package feed

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
)

// waitArm waits for the watcher to arm a timer on the fake clock.
func (c *fakeClock) waitArm(t *testing.T) arm {
	t.Helper()
	select {
	case a := <-c.arms:
		return a
	case <-time.After(3 * time.Second):
		t.Fatal("no timer armed")
	}
	return arm{}
}

// startSettledWatch runs a watcher with a settle on a fake clock; Stale
// stays on real time, like the other watch tests.
func startSettledWatch(t *testing.T, path, consumer string, stale, settle, maxWait time.Duration) (*rig, *fakeClock) {
	t.Helper()
	clock := newFakeClock()
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{path: path, out: &lines{}, cancel: cancel, done: make(chan error, 1)}
	w := &Watcher{Path: path, Account: "default", Consumer: consumer, Every: 20 * time.Millisecond,
		Stale: stale, Settle: settle, MaxWait: maxWait, Clock: clock,
		Out: r.out, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	go func() { r.done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(3 * time.Second):
			t.Error("watcher did not stop on cancel")
		}
	})
	return r, clock
}

// noMoreLines checks, as the other watch tests do, that no line beyond
// want comes within a short while.
func noMoreLines(t *testing.T, out *lines, want int) {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	if got := out.notices(t); len(got) != want {
		t.Fatalf("%d lines %+v, want %d", len(got), got, want)
	}
}

// Five messages a second apart inside a 5s settle print one line, once
// the chat has been quiet for 5s after the last of them.
func TestWatchSettlesABurstIntoOneLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	db, s := writer(t, path)
	defer db.Close()
	r, clock := startSettledWatch(t, path, "c", time.Hour, 5*time.Second, 2*time.Minute)
	time.Sleep(100 * time.Millisecond)

	addRecord(t, s, chatter(1))
	if a, b := clock.waitArm(t), clock.waitArm(t); a.d != 5*time.Second || b.d != 2*time.Minute {
		t.Fatalf("armed %v and %v, want the settle and the max wait", a.d, b.d)
	}
	for id := 2; id <= 5; id++ {
		clock.Advance(time.Second)
		addRecord(t, s, chatter(id))
		if a := clock.waitArm(t); a.d != 5*time.Second {
			t.Fatalf("message %d armed %v, want the settle restarted", id, a.d)
		}
	}
	clock.Advance(5*time.Second - time.Millisecond) // the first settles ran out; the last has not
	noMoreLines(t, r.out, 0)

	clock.Advance(time.Millisecond)
	got := r.out.waitFor(t, 1)
	want := Notice{ChatID: watched, FirstID: 1, LastID: 5, Count: 5}
	if got[0] != want {
		t.Fatalf("line %+v, want %+v", got[0], want)
	}
	noMoreLines(t, r.out, 1)
}
