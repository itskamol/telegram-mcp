package feed

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
)

// armClock reports when a wait arms its timer and never fires it.
type armClock chan time.Duration

func (c armClock) After(d time.Duration) <-chan time.Time {
	c <- d
	return nil
}

// nowClock ends every wait at once.
type nowClock struct{}

func (nowClock) After(time.Duration) <-chan time.Time {
	c := make(chan time.Time, 1)
	c <- time.Time{}
	return c
}

// The wake filter is kept with the consumer across a restart, and the chat
// filter applies before it: a mention in a chat the consumer does not read
// neither wakes it nor counts as pending.
func TestWakeFilterSurvivesARestartAndFollowsTheChatFilter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "feed.db")
	open := func() (*Consumers, *storage.DB) {
		t.Helper()
		db, err := storage.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		s, err := NewStore(ctx, db, "default")
		if err != nil {
			t.Fatal(err)
		}
		return NewConsumers(s, Scope{}, nowClock{}), db
	}
	c, db := open()
	if _, _, err := c.SetFilter(ctx, "c", FilterChange{Chats: &[]int64{-1001}, Wake: WakeAddressed, WakeFrom: &[]int64{99}}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	c, db = open()
	defer db.Close()
	for _, m := range []Record{
		{Message: tele.Message{ChatID: -1001, ID: 1, FromID: 11}},
		{Message: tele.Message{ChatID: -1002, ID: 1, FromID: 11}, MentionsMe: true},
	} {
		if _, err := c.store.UpsertRecord(ctx, storage.KindChannel, 0, m, int(time.Now().Unix())); err != nil {
			t.Fatal(err)
		}
	}
	b, err := c.Next(ctx, "c", Request{Wait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if b.Filter.Wake != WakeAddressed || len(b.Filter.WakeFrom) != 1 || b.Filter.WakeFrom[0] != 99 {
		t.Fatalf("filter after restart: %+v", b.Filter)
	}
	if len(b.Items) != 0 || b.Pending != 1 {
		t.Fatalf("got %d items, pending %d; want none and 1", len(b.Items), b.Pending)
	}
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
