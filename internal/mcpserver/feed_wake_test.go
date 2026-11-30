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
)

// callTool calls a tool and decodes its answer; a tool error comes back as
// its text.
func callTool(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (map[string]any, string) {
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
	out, _ := callTool(t, cs, "set_feed_filter", map[string]any{"consumer": "bot"})
	if out["wake"] != "all" || fmt.Sprint(out["wake_from"]) != "[]" {
		t.Fatalf("default: %v", out)
	}

	out, _ = callTool(t, cs, "set_feed_filter", map[string]any{"consumer": "bot", "wake": "addressed", "wake_from": []any{42, 7}})
	if out["wake"] != "addressed" || fmt.Sprint(out["wake_from"]) != "[42 7]" {
		t.Fatalf("set: %v", out)
	}
	// Omitted fields keep their value, also when another part changes.
	out, _ = callTool(t, cs, "set_feed_filter", map[string]any{"consumer": "bot", "direction": "in"})
	if out["wake"] != "addressed" || fmt.Sprint(out["wake_from"]) != "[42 7]" || out["direction"] != "in" {
		t.Fatalf("kept: %v", out)
	}
	// [] clears the senders; the wake mode stays.
	out, _ = callTool(t, cs, "set_feed_filter", map[string]any{"consumer": "bot", "wake_from": []any{}})
	if out["wake"] != "addressed" || fmt.Sprint(out["wake_from"]) != "[]" {
		t.Fatalf("cleared: %v", out)
	}

	// An unknown value is refused before anything is stored.
	if _, errText := callTool(t, cs, "set_feed_filter", map[string]any{"consumer": "bot", "wake": "mentions", "direction": "out"}); !strings.Contains(errText, "wake must be") {
		t.Fatalf("bad wake: %q", errText)
	}
	out, _ = callTool(t, cs, "set_feed_filter", map[string]any{"consumer": "bot"})
	if out["wake"] != "addressed" || out["direction"] != "in" {
		t.Fatalf("after refusal: %v", out)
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
	if _, errText := callTool(t, cs, "set_feed_filter", map[string]any{"consumer": "c", "wake": "addressed", "wake_from": []any{99}}); errText != "" {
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
