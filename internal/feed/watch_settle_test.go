package feed

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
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

// A quiet message during the settle restarts it and is counted in the line;
// a quiet message alone starts nothing.
func TestWatchSettleRestartsOnAQuietMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	db, s := writer(t, path)
	defer db.Close()
	setWake(t, s, "pos", WakeAddressed)
	r, clock := startSettledWatch(t, path, "pos", time.Hour, 5*time.Second, 2*time.Minute)
	time.Sleep(100 * time.Millisecond)

	addRecord(t, s, chatter(1)) // quiet: no settle starts
	noMoreLines(t, r.out, 0)
	select {
	case a := <-clock.arms:
		t.Fatalf("a quiet message armed %v", a.d)
	default:
	}

	addRecord(t, s, mention(2))
	clock.waitArm(t)
	clock.waitArm(t)
	clock.Advance(4 * time.Second)
	addRecord(t, s, chatter(3))
	if a := clock.waitArm(t); a.d != 5*time.Second {
		t.Fatalf("quiet message armed %v, want the settle restarted", a.d)
	}
	clock.Advance(time.Second) // 5s after the mention: the first settle ran out
	noMoreLines(t, r.out, 0)

	clock.Advance(4 * time.Second)
	got := r.out.waitFor(t, 1)
	want := Notice{ChatID: watched, FirstID: 2, LastID: 2, Count: 1, Quiet: 2}
	if got[0] != want {
		t.Fatalf("line %+v, want %+v", got[0], want)
	}
}

// A chat that never goes quiet prints at the max wait, counted from the
// first waking message; the next message starts a new settle.
func TestWatchSettleEndsAtMaxWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	db, s := writer(t, path)
	defer db.Close()
	r, clock := startSettledWatch(t, path, "c", time.Hour, 5*time.Second, 20*time.Second)
	time.Sleep(100 * time.Millisecond)

	addRecord(t, s, chatter(1))
	clock.waitArm(t)
	clock.waitArm(t)
	id := 1
	for range 4 { // a message every 4s: the settle never runs out
		clock.Advance(4 * time.Second)
		id++
		addRecord(t, s, chatter(id))
		clock.waitArm(t)
	}
	noMoreLines(t, r.out, 0) // 16s in
	clock.Advance(4 * time.Second)
	got := r.out.waitFor(t, 1)
	if want := (Notice{ChatID: watched, FirstID: 1, LastID: 5, Count: 5}); got[0] != want {
		t.Fatalf("line %+v at the max wait, want %+v", got[0], want)
	}

	addRecord(t, s, chatter(6))
	if a, b := clock.waitArm(t), clock.waitArm(t); a.d != 5*time.Second || b.d != 20*time.Second {
		t.Fatalf("armed %v and %v after the max wait, want a new settle", a.d, b.d)
	}
	clock.Advance(5 * time.Second)
	got = r.out.waitFor(t, 2)
	if want := (Notice{ChatID: watched, FirstID: 6, LastID: 6, Count: 1}); got[1] != want {
		t.Fatalf("second line %+v, want %+v", got[1], want)
	}
}

// With settle 0 the watcher prints at once and arms no timer.
func TestWatchSettleZeroPrintsAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	db, s := writer(t, path)
	defer db.Close()
	r, clock := startSettledWatch(t, path, "c", time.Hour, 0, 2*time.Minute)
	time.Sleep(100 * time.Millisecond)
	addRecord(t, s, chatter(1))
	r.out.waitFor(t, 1)
	addRecord(t, s, chatter(2))
	r.out.waitFor(t, 2)
	select {
	case a := <-clock.arms:
		t.Fatalf("settle 0 armed %v", a.d)
	default:
	}
}

// The stale reminder counts from the printed line, not from the first
// message of the settle, and is not held back by a settle; a reminder due
// while a new burst settles comes with that burst's line.
func TestWatchStaleIsNotConfusedBySettle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	db, s := writer(t, path)
	defer db.Close()
	if _, err := readNow(s, context.Background(), "c", 0, 10); err != nil { // consumer exists
		t.Fatal(err)
	}
	r, clock := startSettledWatch(t, path, "c", 150*time.Millisecond, 5*time.Second, 2*time.Minute)
	time.Sleep(60 * time.Millisecond)

	addRecord(t, s, chatter(1))
	clock.waitArm(t)
	clock.waitArm(t)
	time.Sleep(300 * time.Millisecond) // twice Stale, still settling: nothing announced, nothing stale
	noMoreLines(t, r.out, 0)

	clock.Advance(5 * time.Second)
	first := r.out.waitFor(t, 1)[0]
	// The reminder comes Stale after the line, with no settle in between.
	got := r.out.waitFor(t, 2)
	if got[1] != first {
		t.Fatalf("reminder %+v, want %+v", got[1], first)
	}

	// A new burst starts settling; reminders due meanwhile wait for its line.
	addRecord(t, s, chatter(2))
	clock.waitArm(t)
	clock.waitArm(t)
	n := len(r.out.notices(t))
	time.Sleep(400 * time.Millisecond)
	noMoreLines(t, r.out, n)
	clock.Advance(5 * time.Second)
	got = r.out.waitFor(t, n+1)
	if want := (Notice{ChatID: watched, FirstID: 1, LastID: 2, Count: 2}); got[n] != want {
		t.Fatalf("line %+v, want the burst with the unacknowledged message, %+v", got[n], want)
	}
}

func TestCheckSettle(t *testing.T) {
	cases := []struct {
		settle, maxWait time.Duration
		bad             string // part of the error, "" for none
	}{
		{0, 0, ""},
		{0, 2 * time.Minute, ""},
		{30 * time.Second, 2 * time.Minute, ""},
		{2 * time.Minute, 2 * time.Minute, ""},
		{-time.Second, 2 * time.Minute, "negative"},
		{30 * time.Second, 0, "--max-wait"},
		{30 * time.Second, -time.Second, "--max-wait"},
		{3 * time.Minute, 2 * time.Minute, "longer than --max-wait"},
	}
	for _, c := range cases {
		err := CheckSettle(c.settle, c.maxWait)
		switch {
		case c.bad == "" && err != nil:
			t.Errorf("CheckSettle(%v, %v) = %v", c.settle, c.maxWait, err)
		case c.bad != "" && (err == nil || !strings.Contains(err.Error(), c.bad)):
			t.Errorf("CheckSettle(%v, %v) = %v, want an error about %q", c.settle, c.maxWait, err, c.bad)
		}
	}
}
