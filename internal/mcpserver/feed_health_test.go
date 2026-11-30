package mcpserver

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/itskamol/telegram-mcp-go/internal/feed"
)

// An agent learns the health answer from the tool list alone.
func TestSetFeedFilterDescribesHealth(t *testing.T) {
	set := toolNames(t, connectFeed(t, Policy{MaxDelete: 20}, newFeed(t)))["set_feed_filter"].Description
	for _, w := range []string{"only consumer", "pending_waking", "lost", "last_read", "dead_letters", "changes nothing"} {
		if !strings.Contains(set, w) {
			t.Errorf("set_feed_filter does not mention %q", w)
		}
	}
}

// A health read of a consumer that does not exist answers with zeros and
// does not create it: a created consumer would be charged for the
// messages a later prune drops, and report them as lost.
func TestHealthReadDoesNotCreateTheConsumer(t *testing.T) {
	fd := newFeed(t)
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)
	storeMsg(t, fd, 1)

	out, errText := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "new"})
	if errText != "" {
		t.Fatal(errText)
	}
	for _, k := range []string{"cursor", "lost", "dead_letters"} {
		if out[k] != float64(0) {
			t.Errorf("%s = %v, want 0", k, out[k])
		}
	}
	if out["last_read"] != nil {
		t.Errorf("last_read = %v, want none", out["last_read"])
	}
	// A new consumer reads everything buffered.
	if out["pending"] != float64(1) || out["pending_waking"] != float64(1) {
		t.Errorf("pending %v, pending_waking %v; want 1 and 1", out["pending"], out["pending_waking"])
	}

	if _, err := fd.Store.Prune(context.Background(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	storeMsg(t, fd, 2)
	r := result(t, getNew(context.Background(), t, cs, map[string]any{"consumer": "new"}))
	if r.err != nil || r.batch.Gap || r.batch.Lost != 0 || len(r.batch.Messages) != 1 {
		t.Fatalf("after the prune: %+v; the health read must not have created the consumer", r)
	}
}

// Under watch_all a consumer that has not chosen its chats would learn
// about every chat of the account from its counts, so it gets zeros, even
// when its row exists because another part of its filter was set.
func TestWatchAllHealthHidesCountsUntilChatsAreChosen(t *testing.T) {
	ctx := context.Background()
	fd := scopedFeed(t, feed.Scope{All: true})
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)
	if _, errText := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "pos", "direction": "in"}); errText != "" {
		t.Fatal(errText)
	}
	groupMsg(t, fd, 1, 11, feed.Record{MentionsMe: true})
	if _, err := fd.Store.Prune(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	groupMsg(t, fd, 2, 11, feed.Record{MentionsMe: true})
	if err := fd.Store.DeadLetter(ctx, -1002, 3, errors.New("broken")); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"pos", "absent"} {
		out, errText := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": name})
		if errText != "" {
			t.Fatal(errText)
		}
		for _, k := range []string{"pending", "pending_waking", "lost", "dead_letters"} {
			if out[k] != float64(0) {
				t.Errorf("%s: %s = %v, want 0 before chats are chosen", name, k, out[k])
			}
		}
	}

	// Once it chooses, it sees its counts.
	out, _ := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "pos", "chat_ids": []any{}})
	if out["pending"] != float64(1) || out["lost"] != float64(1) || out["dead_letters"] != float64(1) {
		t.Fatalf("after choosing: %v", out)
	}
}

// pending and pending_waking are what the next read returns, and lost is
// the next batch's lost; the health read itself acknowledges nothing.
func TestHealthMatchesTheNextBatch(t *testing.T) {
	fd, _, cs := addressedFeed(t)
	groupMsg(t, fd, 1, 11, feed.Record{})
	groupMsg(t, fd, 2, 12, feed.Record{MentionsMe: true})
	groupMsg(t, fd, 3, 99, feed.Record{})

	out, _ := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "c"})
	if out["pending"] != float64(3) || out["pending_waking"] != float64(2) || out["wake"] != "addressed" {
		t.Fatalf("health: %v, want pending 3, pending_waking 2", out)
	}
	b := wakeResult(t, waitNew(t, cs, map[string]any{"consumer": "c"}))
	waking := 0
	for _, m := range b.Messages {
		if m.Wakes {
			waking++
		}
	}
	if len(b.Messages) != 3 || waking != 2 {
		t.Fatalf("batch: %+v", b)
	}

	// Unacknowledged messages expire: health and the next batch agree.
	if _, err := fd.Store.Prune(context.Background(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	out, _ = filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "c"})
	r := result(t, getNew(context.Background(), t, cs, map[string]any{"consumer": "c"}))
	if r.err != nil || out["lost"] != float64(r.batch.Lost) || r.batch.Lost != 3 || out["pending"] != float64(0) {
		t.Fatalf("health %v, batch %+v; want lost 3 in both", out, r)
	}
	// Acknowledged past the loss, both drop it.
	r = result(t, getNew(context.Background(), t, cs, map[string]any{"consumer": "c", "ack_cursor": r.batch.Cursor}))
	out, _ = filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "c"})
	if r.err != nil || r.batch.Lost != 0 || out["lost"] != float64(0) || out["cursor"] != float64(r.batch.Cursor) {
		t.Fatalf("after ack: health %v, batch %+v", out, r)
	}
}
