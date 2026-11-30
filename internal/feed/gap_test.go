package feed

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
)

// retention is the cutoff these tests prune at; oldDate is before it.
var (
	retention = 7 * 24 * time.Hour
	oldDate   = int(time.Now().Add(-10 * 24 * time.Hour).Unix())
)

func putOld(t *testing.T, s *Store, m tele.Message) {
	t.Helper()
	if _, err := s.UpsertRecord(context.Background(), storage.KindChannel, 0, Record{Message: m}, oldDate); err != nil {
		t.Fatal(err)
	}
}

func prune(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.Prune(context.Background(), time.Now().Add(-retention)); err != nil {
		t.Fatal(err)
	}
}

func next(t *testing.T, c *Consumers, consumer string, ack int64) Batch {
	t.Helper()
	b, err := c.Next(context.Background(), consumer, Request{Ack: ack})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Cause 1: the gap mark was account-wide, so a consumer filtered to a
// quiet chat stayed behind it whenever another chat's messages expired.
func TestPruningAnotherChatIsNoGap(t *testing.T) {
	s := newStore(t)
	c := NewConsumers(s, Scope{}, SystemClock)
	ctx := context.Background()
	const other = -1001234
	if _, _, err := s.SetFilter(ctx, "pos", FilterChange{Chats: &[]int64{group}}); err != nil {
		t.Fatal(err)
	}
	put(t, s, storage.KindChannel, msg(group, 1, 0, "a"))
	b := next(t, c, "pos", 0)
	b = next(t, c, "pos", b.Cursor) // read and acknowledged
	putOld(t, s, msg(other, 2, 0, "b, in a chat pos does not read"))
	prune(t, s)
	for i := range 3 {
		b = next(t, c, "pos", b.Cursor)
		if b.Gap || b.Lost != 0 {
			t.Fatalf("call %d: gap %v lost %d, but nothing pos reads was pruned", i, b.Gap, b.Lost)
		}
	}
}

func TestPruningUnreadMessagesIsALoss(t *testing.T) {
	s := newStore(t)
	c := NewConsumers(s, Scope{}, SystemClock)
	ctx := context.Background()
	const other = -1001234
	if _, _, err := s.SetFilter(ctx, "pos", FilterChange{Chats: &[]int64{group}}); err != nil {
		t.Fatal(err)
	}
	putOld(t, s, msg(group, 1, 0, "read"))
	b := next(t, c, "pos", 0)
	b = next(t, c, "pos", b.Cursor) // message 1 read and acknowledged
	putOld(t, s, msg(group, 2, 0, "unread"))
	putOld(t, s, msg(other, 3, 0, "another chat"))
	putOld(t, s, msg(group, 4, 0, "unread"))
	put(t, s, storage.KindChannel, msg(group, 5, 0, "still buffered"))
	prune(t, s)

	b = next(t, c, "pos", b.Cursor)
	if !b.Gap || b.Lost != 2 || len(b.Items) != 1 || b.Items[0].ID != 5 {
		t.Fatalf("after the prune: gap %v lost %d items %+v", b.Gap, b.Lost, b.Items)
	}
	for i := range 2 { // not acknowledged: the loss repeats
		if again := next(t, c, "pos", 0); !again.Gap || again.Lost != 2 {
			t.Fatalf("repeat %d: gap %v lost %d", i, again.Gap, again.Lost)
		}
	}
	b = next(t, c, "pos", b.Cursor)
	if b.Gap || b.Lost != 0 {
		t.Fatalf("after acking past the loss: gap %v lost %d", b.Gap, b.Lost)
	}
	// A consumer created after the prune never had those messages to lose.
	if late := next(t, c, "late", 0); late.Gap || late.Lost != 0 || len(late.Items) != 1 {
		t.Fatalf("consumer created after the prune: gap %v lost %d items %+v", late.Gap, late.Lost, late.Items)
	}
}

// failClock fails a test whose wait arms a timer.
type failClock struct{ t *testing.T }

func (c failClock) After(time.Duration) <-chan time.Time {
	c.t.Error("waited although a loss was pending")
	return time.After(0)
}

// A loss is news: a waiting consumer gets it at once, not at the timeout.
func TestWaitReturnsALossAtOnce(t *testing.T) {
	s := newStore(t)
	c := NewConsumers(s, Scope{}, failClock{t})
	next(t, c, "pos", 0) // the consumer exists before the prune
	putOld(t, s, msg(group, 1, 0, "unread"))
	prune(t, s)
	b, err := c.Next(context.Background(), "pos", Request{Wait: 10 * time.Second})
	if err != nil || !b.Gap || b.Lost != 1 || len(b.Items) != 0 {
		t.Fatalf("wait with a loss pending: %+v %v", b, err)
	}
}

// Pruned outgoing messages are no loss for an incoming-only consumer.
func TestPruningTheOtherDirectionIsNoGap(t *testing.T) {
	s := newStore(t)
	c := NewConsumers(s, Scope{}, SystemClock)
	ctx := context.Background()
	if _, _, err := s.SetFilter(ctx, "in", FilterChange{Direction: DirectionIn}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetFilter(ctx, "both", FilterChange{Direction: DirectionBoth}); err != nil {
		t.Fatal(err)
	}
	mine := msg(group, 1, 0, "mine")
	mine.Out = true
	putOld(t, s, mine)
	putOld(t, s, msg(group, 2, 0, "theirs"))
	prune(t, s)
	if b := next(t, c, "in", 0); !b.Gap || b.Lost != 1 {
		t.Fatalf("incoming-only consumer: gap %v lost %d, want only the incoming one lost", b.Gap, b.Lost)
	}
	if b := next(t, c, "both", 0); !b.Gap || b.Lost != 2 {
		t.Fatalf("both directions: gap %v lost %d, want 2", b.Gap, b.Lost)
	}
}

// A database from before per-consumer losses kept one account-wide mark;
// its consumers behind that mark must not read as having lost anything.
func TestOldMarkIsNoGapAfterMigrating(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// The tables as the previous version created them.
	if _, err := db.SQL.Exec(`
		CREATE TABLE feed_counter (account TEXT PRIMARY KEY, seq INTEGER NOT NULL DEFAULT 0,
			pruned_through INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE feed_consumers (account TEXT NOT NULL, name TEXT NOT NULL,
			committed INTEGER NOT NULL DEFAULT 0, delivered INTEGER NOT NULL DEFAULT 0,
			chat_ids TEXT NOT NULL DEFAULT '', direction TEXT NOT NULL DEFAULT 'both',
			chats_chosen INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (account, name));
		INSERT INTO feed_counter VALUES ('default', 9, 8);
		INSERT INTO feed_consumers VALUES ('default', 'pos', 3, 3, '', 'both', 1)`); err != nil {
		t.Fatal(err)
	}
	for range 2 { // and again, on the next start
		if _, err := NewStore(ctx, db, "default"); err != nil {
			t.Fatal(err)
		}
	}
	s, err := NewStore(ctx, db, "default")
	if err != nil {
		t.Fatal(err)
	}
	c := NewConsumers(s, Scope{}, SystemClock)
	b := next(t, c, "pos", 0)
	if b.Gap || b.Lost != 0 || b.Cursor != 3 {
		t.Fatalf("migrated consumer behind the old mark: gap %v lost %d cursor %d", b.Gap, b.Lost, b.Cursor)
	}
	// The counter carries on, so the next message is still delivered.
	put(t, s, storage.KindChannel, msg(group, 1, 0, "after the upgrade"))
	if b = next(t, c, "pos", 0); len(b.Items) != 1 || b.Items[0].Seq != 10 || b.Gap {
		t.Fatalf("after the upgrade: %+v", b)
	}
}

// Cause 2: an old message edited recently holds a high seq, and pruning
// it by its original date moved the mark above newer buffered messages.
// The consumer here had already read the edit.
func TestPruningAnEditAlreadyReadIsNoGap(t *testing.T) {
	s := newStore(t)
	c := NewConsumers(s, Scope{}, SystemClock)
	putOld(t, s, msg(group, 1, 0, "old"))
	put(t, s, storage.KindChannel, msg(group, 2, 0, "newer"))
	putOld(t, s, msg(group, 1, 1000, "old, edited")) // seq 3, date still old
	b := next(t, c, "pos", 0)
	b = next(t, c, "pos", b.Cursor) // read the edit and acknowledged it
	prune(t, s)
	for i := range 3 {
		b = next(t, c, "pos", b.Cursor)
		if b.Gap || b.Lost != 0 {
			t.Fatalf("call %d: gap %v lost %d, but pos had read the edit", i, b.Gap, b.Lost)
		}
	}
}

// The same edit, pruned while the consumer was between the original and
// the edit: the edit was never read, so it is a real loss of one. It
// clears once the consumer acks the batch that reported it, even with
// nothing newer to carry the cursor forward.
func TestPruningAnUnreadEditIsALossOfOne(t *testing.T) {
	s := newStore(t)
	c := NewConsumers(s, Scope{}, SystemClock)
	putOld(t, s, msg(group, 1, 0, "old"))
	b := next(t, c, "pos", 0)
	b = next(t, c, "pos", b.Cursor) // read the original
	put(t, s, storage.KindChannel, msg(group, 2, 0, "newer"))
	putOld(t, s, msg(group, 1, 1000, "old, edited"))
	prune(t, s)
	b = next(t, c, "pos", b.Cursor)
	if !b.Gap || b.Lost != 1 || len(b.Items) != 1 || b.Items[0].ID != 2 {
		t.Fatalf("first read after the prune: gap %v lost %d items %+v", b.Gap, b.Lost, b.Items)
	}
	again := next(t, c, "pos", 0)
	if !again.Gap || again.Lost != 1 {
		t.Fatalf("unacknowledged: gap %v lost %d, want it repeated", again.Gap, again.Lost)
	}
	b = next(t, c, "pos", b.Cursor)
	if b.Gap || b.Lost != 0 || len(b.Items) != 0 {
		t.Fatalf("after acking past the loss: gap %v lost %d items %+v", b.Gap, b.Lost, b.Items)
	}
}
