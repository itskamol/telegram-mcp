package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/feed"
	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
)

// filterCall calls a tool and decodes its answer; a tool error comes back as
// its text.
func filterCall(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (map[string]any, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError {
		return nil, text
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s: %v in %s", tool, err, text)
	}
	return out, ""
}

func TestSetFeedFilterStoresTheWakeFilter(t *testing.T) {
	cs := connectFeed(t, Policy{MaxDelete: 20}, newFeed(t))

	// A new consumer wakes for everything, as consumers always did.
	out, _ := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "bot"})
	if out["wake"] != "all" || fmt.Sprint(out["wake_from"]) != "[]" {
		t.Fatalf("default: %v", out)
	}

	out, _ = filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "bot", "wake": "addressed", "wake_from": []any{42, 7}})
	if out["wake"] != "addressed" || fmt.Sprint(out["wake_from"]) != "[42 7]" {
		t.Fatalf("set: %v", out)
	}
	// Omitted fields keep their value, also when another part changes.
	out, _ = filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "bot", "direction": "in"})
	if out["wake"] != "addressed" || fmt.Sprint(out["wake_from"]) != "[42 7]" || out["direction"] != "in" {
		t.Fatalf("kept: %v", out)
	}
	// [] clears the senders; the wake mode stays.
	out, _ = filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "bot", "wake_from": []any{}})
	if out["wake"] != "addressed" || fmt.Sprint(out["wake_from"]) != "[]" {
		t.Fatalf("cleared: %v", out)
	}

	// An unknown value is refused before anything is stored.
	if _, errText := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "bot", "wake": "mentions", "direction": "out"}); !strings.Contains(errText, "wake must be") {
		t.Fatalf("bad wake: %q", errText)
	}
	out, _ = filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "bot"})
	if out["wake"] != "addressed" || out["direction"] != "in" {
		t.Fatalf("after refusal: %v", out)
	}
}

// An agent learns the wake filter from the tool list alone.
func TestFeedToolsDescribeTheWakeFilter(t *testing.T) {
	tools := toolNames(t, connectFeed(t, Policy{MaxDelete: 20}, newFeed(t)))
	get := tools["get_new_messages"].Description
	for _, w := range []string{"wake filter", "pending", "wakes"} {
		if !strings.Contains(get, w) {
			t.Errorf("get_new_messages does not mention %q", w)
		}
	}
	set := tools["set_feed_filter"].Description
	for _, w := range []string{"wake", "addressed", "wake_from", "never hides"} {
		if !strings.Contains(set, w) {
			t.Errorf("set_feed_filter does not mention %q", w)
		}
	}
}

// groupMsg buffers a message of a group chat between other people; the
// record says whether it is for this account.
func groupMsg(t *testing.T, fd *Feed, id int, from int64, r feed.Record) {
	t.Helper()
	r.ChatID, r.ID, r.FromID, r.Text = -1001, id, from, "chatter"
	if _, err := fd.Store.UpsertRecord(context.Background(), storage.KindChannel, 0, r, int(time.Now().Unix())); err != nil {
		t.Fatal(err)
	}
}

type wakeBatch struct {
	Messages []struct {
		ID    int  `json:"id"`
		Wakes bool `json:"wakes"`
	} `json:"messages"`
	Cursor  int64 `json:"cursor"`
	Pending int   `json:"pending"`
}

// waitNew calls get_new_messages in the background and decodes the batch.
func waitNew(t *testing.T, cs *mcp.ClientSession, args map[string]any) <-chan wakeBatch {
	t.Helper()
	done := make(chan wakeBatch, 1)
	go func() {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_new_messages", Arguments: args})
		var b wakeBatch
		if err != nil || res.IsError {
			t.Errorf("get_new_messages: %v %+v", err, res)
		} else {
			raw, _ := json.Marshal(res.StructuredContent)
			_ = json.Unmarshal(raw, &b)
		}
		done <- b
	}()
	return done
}

func wakeResult(t *testing.T, done <-chan wakeBatch) wakeBatch {
	t.Helper()
	select {
	case b := <-done:
		return b
	case <-time.After(10 * time.Second):
		t.Fatal("get_new_messages did not return")
		return wakeBatch{}
	}
}

// addressedFeed is a feed whose consumer "c" wakes only when addressed,
// or for sender 99.
func addressedFeed(t *testing.T) (*Feed, *fakeClock, *mcp.ClientSession) {
	t.Helper()
	clock := newFakeClock()
	fd := waitFeed(t, clock)
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)
	if _, errText := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "c", "wake": "addressed", "wake_from": []any{99}}); errText != "" {
		t.Fatal(errText)
	}
	return fd, clock, cs
}

func TestAddressedWaitSleepsThroughOtherPeople(t *testing.T) {
	fd, clock, cs := addressedFeed(t)
	groupMsg(t, fd, 1, 11, feed.Record{})
	groupMsg(t, fd, 2, 12, feed.Record{})

	done := waitNew(t, cs, map[string]any{"consumer": "c", "wait_seconds": 10})
	armed(t, clock)
	groupMsg(t, fd, 3, 11, feed.Record{}) // stored during the wait: quiet too
	clock.fire <- time.Time{}
	b := wakeResult(t, done)
	if len(b.Messages) != 0 || b.Pending != 3 || b.Cursor != 0 {
		t.Fatalf("got %+v, want no messages, pending 3, cursor 0", b)
	}
}

// Each kind of message for this account ends an addressed wait, and the
// batch brings the quiet messages before it as context.
func TestAddressedWaitEndsForTheAccount(t *testing.T) {
	for name, store := range map[string]func(*testing.T, *Feed){
		"mention":   func(t *testing.T, fd *Feed) { groupMsg(t, fd, 3, 11, feed.Record{MentionsMe: true}) },
		"reply":     func(t *testing.T, fd *Feed) { groupMsg(t, fd, 3, 11, feed.Record{ReplyToMe: true}) },
		"wake_from": func(t *testing.T, fd *Feed) { groupMsg(t, fd, 3, 99, feed.Record{}) },
		"private": func(t *testing.T, fd *Feed) {
			if _, err := fd.Store.UpsertRecord(context.Background(), storage.KindUser, 0,
				feed.Record{Message: tele.Message{ChatID: 11, ID: 3, FromID: 11, Text: "hi"}}, int(time.Now().Unix())); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fd, clock, cs := addressedFeed(t)
			groupMsg(t, fd, 1, 11, feed.Record{})
			groupMsg(t, fd, 2, 12, feed.Record{})
			done := waitNew(t, cs, map[string]any{"consumer": "c", "wait_seconds": 10})
			armed(t, clock)
			store(t, fd)
			b := wakeResult(t, done)
			if len(b.Messages) != 3 || b.Pending != 0 {
				t.Fatalf("got %+v, want the 3 pending messages", b)
			}
			for i, m := range b.Messages {
				if m.ID != i+1 || m.Wakes != (i == 2) {
					t.Errorf("message %d: %+v", i, m)
				}
			}
		})
	}
}

// A waking message beyond the limit still ends the wait; the batch starts
// with the quiet messages before it.
func TestWakingMessageBeyondTheLimitEndsAWait(t *testing.T) {
	fd, clock, cs := addressedFeed(t)
	groupMsg(t, fd, 1, 11, feed.Record{})
	groupMsg(t, fd, 2, 12, feed.Record{})
	done := waitNew(t, cs, map[string]any{"consumer": "c", "wait_seconds": 10, "limit": 1})
	armed(t, clock)
	groupMsg(t, fd, 3, 11, feed.Record{MentionsMe: true})
	if b := wakeResult(t, done); len(b.Messages) != 1 || b.Messages[0].ID != 1 || b.Messages[0].Wakes {
		t.Fatalf("got %+v", b)
	}
}

// The account's own messages in a private chat are not addressed to it.
func TestOwnPrivateMessageDoesNotWake(t *testing.T) {
	fd, clock, cs := addressedFeed(t)
	if _, err := fd.Store.UpsertRecord(context.Background(), storage.KindUser, 0,
		feed.Record{Message: tele.Message{ChatID: 11, ID: 1, Out: true, Text: "mine"}}, int(time.Now().Unix())); err != nil {
		t.Fatal(err)
	}
	done := waitNew(t, cs, map[string]any{"consumer": "c", "wait_seconds": 10})
	armed(t, clock)
	clock.fire <- time.Time{}
	if b := wakeResult(t, done); len(b.Messages) != 0 || b.Pending != 1 {
		t.Fatalf("got %+v", b)
	}
}

// The wake filter only decides what ends a wait: a read without one gets
// the quiet messages, and acknowledging them moves the cursor past them.
func TestQuietMessagesAreReadAndAcknowledged(t *testing.T) {
	fd, clock, cs := addressedFeed(t)
	groupMsg(t, fd, 1, 11, feed.Record{})
	groupMsg(t, fd, 2, 12, feed.Record{})

	b := wakeResult(t, waitNew(t, cs, map[string]any{"consumer": "c"}))
	if len(b.Messages) != 2 || b.Messages[0].Wakes || b.Messages[1].Wakes || b.Pending != 0 {
		t.Fatalf("read without a wait: %+v", b)
	}

	// Acknowledged quiet messages are gone, so nothing is pending.
	done := waitNew(t, cs, map[string]any{"consumer": "c", "ack_cursor": b.Cursor, "wait_seconds": 10})
	armed(t, clock)
	clock.fire <- time.Time{}
	if after := wakeResult(t, done); len(after.Messages) != 0 || after.Pending != 0 || after.Cursor != b.Cursor {
		t.Fatalf("after ack: %+v, cursor was %d", after, b.Cursor)
	}
}

func TestEditThatAddressesTheAccountEndsAWait(t *testing.T) {
	fd, clock, cs := addressedFeed(t)
	groupMsg(t, fd, 1, 11, feed.Record{})
	done := waitNew(t, cs, map[string]any{"consumer": "c", "wait_seconds": 10})
	armed(t, clock)
	edit := feed.Record{MentionsMe: true}
	edit.EditDate = int(time.Now().Unix())
	groupMsg(t, fd, 1, 11, edit)
	if b := wakeResult(t, done); len(b.Messages) != 1 || !b.Messages[0].Wakes {
		t.Fatalf("got %+v", b)
	}
}

// The read filter applies first: a message it skips neither wakes nor
// counts as pending.
func TestReadFilterAppliesBeforeTheWakeFilter(t *testing.T) {
	fd, clock, cs := addressedFeed(t)
	if _, errText := filterCall(t, cs, "set_feed_filter", map[string]any{"consumer": "c", "direction": "in"}); errText != "" {
		t.Fatal(errText)
	}
	own := feed.Record{MentionsMe: true}
	own.Out = true
	groupMsg(t, fd, 1, 99, own)
	groupMsg(t, fd, 2, 11, feed.Record{})
	done := waitNew(t, cs, map[string]any{"consumer": "c", "wait_seconds": 10})
	armed(t, clock)
	clock.fire <- time.Time{}
	if b := wakeResult(t, done); len(b.Messages) != 0 || b.Pending != 1 {
		t.Fatalf("got %+v, want only the incoming quiet message pending", b)
	}
}

// A consumer that never set a wake filter wakes for every message, as
// before.
func TestExistingConsumerWakesForEverything(t *testing.T) {
	clock := newFakeClock()
	fd := waitFeed(t, clock)
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)
	done := waitNew(t, cs, map[string]any{"consumer": "c", "wait_seconds": 10})
	armed(t, clock)
	groupMsg(t, fd, 1, 11, feed.Record{})
	if b := wakeResult(t, done); len(b.Messages) != 1 || !b.Messages[0].Wakes {
		t.Fatalf("got %+v", b)
	}
}
