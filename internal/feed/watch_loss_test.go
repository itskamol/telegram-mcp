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

// raw returns the collected lines as written.
func (l *lines) raw() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range strings.Split(strings.TrimSpace(l.buf.String()), "\n") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// waitForRaw polls until want lines exist and returns them as written.
func (l *lines) waitForRaw(t *testing.T, want int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := l.raw(); len(got) >= want {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got lines %q, want %d", l.raw(), want)
	return nil
}

// noMoreRaw checks that no line beyond want comes within a short while.
func noMoreRaw(t *testing.T, out *lines, want int) {
	t.Helper()
	time.Sleep(150 * time.Millisecond)
	if got := out.raw(); len(got) != want {
		t.Fatalf("lines %q, want %d", got, want)
	}
}

// A loss is news for watch as for get_new_messages: a line {"lost":N}
// comes when one appears or grows, once, and again for a new loss after
// the consumer acknowledged past the old one. Quiet messages pruned under
// the addressed wake filter are a loss all the same.
func TestWatchAnnouncesALossOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "w.db")
	db, s := writer(t, path)
	defer db.Close()
	setWake(t, s, "c", WakeAddressed)
	r := startWatch(t, path, "c", time.Hour)
	time.Sleep(100 * time.Millisecond)

	putOld(t, s, msg(watched, 1, 0, "quiet, never read"))
	prune(t, s)
	if got := r.out.waitForRaw(t, 1); got[0] != `{"lost":1}` {
		t.Fatalf("lines %q, want a loss line", got)
	}
	addRecord(t, s, chatter(2)) // a change, but the loss is not news again
	noMoreRaw(t, r.out, 1)

	putOld(t, s, msg(watched, 3, 0, "quiet, never read"))
	prune(t, s)
	if got := r.out.waitForRaw(t, 2); got[1] != `{"lost":2}` {
		t.Fatalf("lines %q, want the grown loss", got)
	}

	b, err := readNow(s, ctx, "c", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readNow(s, ctx, "c", b.Cursor, 10); err != nil { // acknowledged past the loss
		t.Fatal(err)
	}
	noMoreRaw(t, r.out, 2)

	putOld(t, s, msg(watched, 4, 0, "quiet, never read"))
	prune(t, s)
	if got := r.out.waitForRaw(t, 3); got[2] != `{"lost":1}` {
		t.Fatalf("lines %q, want the new loss", got)
	}
}

// A loss ends a settle at once, as it ends get_new_messages' settle: the
// lines come without waiting for the chat to go quiet.
func TestWatchLossEndsASettle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	db, s := writer(t, path)
	defer db.Close()
	setWake(t, s, "c", WakeAll) // the consumer exists, so the prune counts its loss
	r, clock := startSettledWatch(t, path, "c", time.Hour, 5*time.Second, 2*time.Minute)
	time.Sleep(100 * time.Millisecond)

	addRecord(t, s, chatter(1)) // starts a settle
	clock.waitArm(t)
	clock.waitArm(t)
	putOld(t, s, msg(watched, 2, 0, "expires unread"))
	prune(t, s)
	got := r.out.waitForRaw(t, 2)
	if got[0] != `{"lost":1}` || !strings.Contains(got[1], `"first_id":1`) {
		t.Fatalf("lines %q, want the loss and the settling chat at once", got)
	}
}

// startWatchAll runs a watcher for a server with watch_all on.
func startWatchAll(t *testing.T, path, consumer string) *lines {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	out := &lines{}
	w := &Watcher{Path: path, Account: "default", Consumer: consumer, Every: 20 * time.Millisecond,
		Stale: time.Hour, WatchAll: true, Out: out, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return out
}

// Under watch_all, watch tells a consumer that has not chosen its chats
// nothing, not even a loss, as get_new_messages refuses it; once it
// chooses, it hears.
func TestWatchAllIsSilentUntilChatsAreChosen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "w.db")
	db, s := writer(t, path)
	defer db.Close()
	// The consumer exists, so it has a loss to hide, but chose no chats.
	if _, _, err := s.SetFilter(ctx, "c", FilterChange{Direction: DirectionBoth}); err != nil {
		t.Fatal(err)
	}
	out := startWatchAll(t, path, "c")
	time.Sleep(100 * time.Millisecond)

	addRecord(t, s, chatter(1))
	putOld(t, s, msg(watched, 2, 0, "expires"))
	prune(t, s)
	noMoreRaw(t, out, 0)

	if _, _, err := s.SetFilter(ctx, "c", FilterChange{Chats: &[]int64{}}); err != nil {
		t.Fatal(err)
	}
	if got := out.waitForRaw(t, 2); got[0] != `{"lost":1}` || !strings.Contains(got[1], `"first_id":1`) {
		t.Fatalf("lines %q, want the loss and the message once chats are chosen", got)
	}
}

// A database of a server older than the wake filter and last_read still
// has chats_chosen and the loss columns: watch reads them, so watch_all
// keeps an unchosen consumer silent and a chosen one hears of its loss.
func TestWatchReadsChoiceAndLossOnAnOlderDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, s := writer(t, path)
	defer db.Close()
	add(t, s, watched, 5, 0) // unacknowledged backlog
	if _, err := db.SQL.Exec(`ALTER TABLE feed_consumers DROP COLUMN last_read;
		ALTER TABLE feed_consumers DROP COLUMN wake;
		ALTER TABLE feed_consumers DROP COLUMN wake_from;
		ALTER TABLE feed_messages DROP COLUMN mentions_me;
		ALTER TABLE feed_messages DROP COLUMN reply_to_me;
		ALTER TABLE feed_messages DROP COLUMN from_id;
		INSERT INTO feed_consumers (account, name, committed, delivered, chats_chosen, lost, lost_through)
		VALUES ('default', 'unchosen', 0, 0, 0, 2, 9), ('default', 'chosen', 0, 0, 1, 2, 9)`); err != nil {
		t.Fatal(err)
	}
	unchosen, chosen := startWatchAll(t, path, "unchosen"), startWatchAll(t, path, "chosen")
	if got := chosen.waitForRaw(t, 2); got[0] != `{"lost":2}` || !strings.Contains(got[1], `"first_id":5`) {
		t.Fatalf("chosen consumer: lines %q, want its loss and the backlog", got)
	}
	noMoreRaw(t, unchosen, 0)
}
