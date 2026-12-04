package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/dlclient"
	"github.com/itskamol/telegram-mcp-go/internal/feed"
	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
)

// fakeClock hands out a timer a test fires by hand, and says when a wait
// arms it: by then the waiter has read the buffer and is about to block.
type fakeClock struct {
	armed chan time.Duration
	fire  chan time.Time
	onArm func() // runs as the timer is armed; set before the call
}

func newFakeClock() *fakeClock {
	return &fakeClock{armed: make(chan time.Duration, 1), fire: make(chan time.Time)}
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	if c.onArm != nil {
		c.onArm()
	}
	c.armed <- d
	return c.fire
}

// waitFeed is a watch buffer on a temporary database whose waits run on
// clock.
func waitFeed(t *testing.T, clock feed.Clock) *Feed {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := feed.NewStore(context.Background(), db, "default")
	if err != nil {
		t.Fatal(err)
	}
	return &Feed{Store: store, Consumers: feed.NewConsumers(store, feed.Scope{}, clock)}
}

func storeMsg(t *testing.T, fd *Feed, id int) {
	t.Helper()
	if _, err := fd.Store.UpsertRecord(context.Background(), storage.KindUser, 0,
		feed.Record{Message: tele.Message{ChatID: 5, ID: id, Text: "hi"}}, int(time.Now().Unix())); err != nil {
		t.Error(err)
	}
}

type batchOut struct {
	Messages []struct {
		Seq int64 `json:"seq"`
		ID  int   `json:"id"`
	} `json:"messages"`
	Cursor int64 `json:"cursor"`
	Gap    bool  `json:"gap"`
	Lost   int64 `json:"lost"`
}

type callResult struct {
	batch batchOut
	err   error
}

// getNew calls get_new_messages in the background; a tool error comes
// back as err.
func getNew(ctx context.Context, t *testing.T, cs *mcp.ClientSession, args map[string]any) <-chan callResult {
	t.Helper()
	done := make(chan callResult, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_new_messages", Arguments: args})
		if err != nil {
			done <- callResult{err: err}
			return
		}
		if res.IsError {
			done <- callResult{err: &toolError{res.Content[0].(*mcp.TextContent).Text}}
			return
		}
		var b batchOut
		raw, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(raw, &b); err != nil {
			done <- callResult{err: err}
			return
		}
		done <- callResult{batch: b}
	}()
	return done
}

type toolError struct{ text string }

func (e *toolError) Error() string { return e.text }

// result waits for a call; the bound only guards a broken test, it is
// never the expected way out.
func result(t *testing.T, done <-chan callResult) callResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("get_new_messages did not return")
		return callResult{}
	}
}

func armed(t *testing.T, c *fakeClock) time.Duration {
	t.Helper()
	select {
	case d := <-c.armed:
		return d
	case <-time.After(10 * time.Second):
		t.Fatal("the wait never armed its timer")
		return 0
	}
}

func TestWaitEndsWhenAMessageIsStored(t *testing.T) {
	clock := newFakeClock()
	fd := waitFeed(t, clock)
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)

	done := getNew(context.Background(), t, cs, map[string]any{"consumer": "c", "wait_seconds": 10})
	armed(t, clock)
	storeMsg(t, fd, 1)
	r := result(t, done)
	if r.err != nil || len(r.batch.Messages) != 1 || r.batch.Messages[0].ID != 1 {
		t.Fatalf("got %+v", r)
	}
}

func TestMessageStoredBeforeTheWaitStillEndsIt(t *testing.T) {
	clock := newFakeClock()
	fd := waitFeed(t, clock)
	// Stored after the empty read, before the wait blocks.
	clock.onArm = func() { storeMsg(t, fd, 1) }
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)

	done := getNew(context.Background(), t, cs, map[string]any{"consumer": "c", "wait_seconds": 10})
	armed(t, clock)
	r := result(t, done)
	if r.err != nil || len(r.batch.Messages) != 1 {
		t.Fatalf("got %+v", r)
	}
}

func TestWaitEndsEmptyAtWaitSeconds(t *testing.T) {
	clock := newFakeClock()
	fd := waitFeed(t, clock)
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)

	for _, tc := range []struct {
		seconds int
		want    time.Duration
	}{{10, 10 * time.Second}, {100, 45 * time.Second}} {
		done := getNew(context.Background(), t, cs, map[string]any{"consumer": "c", "wait_seconds": tc.seconds})
		if d := armed(t, clock); d != tc.want {
			t.Errorf("wait_seconds %d waits %s, want %s", tc.seconds, d, tc.want)
		}
		clock.fire <- time.Time{}
		r := result(t, done)
		if r.err != nil || len(r.batch.Messages) != 0 || r.batch.Messages == nil {
			t.Fatalf("wait_seconds %d: %+v", tc.seconds, r)
		}
	}

	// Without wait_seconds nothing waits.
	r := result(t, getNew(context.Background(), t, cs, map[string]any{"consumer": "c"}))
	if r.err != nil || len(r.batch.Messages) != 0 {
		t.Fatalf("no wait: %+v", r)
	}
}

func TestCancelledWaitEndsWithAnError(t *testing.T) {
	clock := newFakeClock()
	fd := waitFeed(t, clock)
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)

	ctx, cancel := context.WithCancel(context.Background())
	done := getNew(ctx, t, cs, map[string]any{"consumer": "c", "wait_seconds": 10})
	armed(t, clock)
	cancel()
	if r := result(t, done); r.err == nil {
		t.Fatalf("cancelled wait answered %+v", r)
	}
}

// A delete or a prune wakes the wait, but finds nothing to return: the
// wait goes on and returns the next stored message, not an empty batch.
func TestDeleteAndPruneDuringAWait(t *testing.T) {
	clock := newFakeClock()
	fd := waitFeed(t, clock)
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)
	ctx := context.Background()

	storeMsg(t, fd, 1)
	storeMsg(t, fd, 2)
	first := result(t, getNew(ctx, t, cs, map[string]any{"consumer": "c"}))
	if first.err != nil || len(first.batch.Messages) != 2 {
		t.Fatalf("first read: %+v", first)
	}

	done := getNew(ctx, t, cs, map[string]any{"consumer": "c", "ack_cursor": first.batch.Cursor, "wait_seconds": 10})
	armed(t, clock)
	if _, err := fd.Store.DeleteNonChannel(ctx, []int{1}); err != nil {
		t.Fatal(err)
	}
	if n, err := fd.Store.Prune(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := fd.Store.UpsertRecord(ctx, storage.KindUser, 0, feed.Record{Message: tele.Message{ChatID: 5, ID: 3, Text: "new"}},
		int(time.Now().Add(2*time.Hour).Unix())); err != nil {
		t.Fatal(err)
	}
	r := result(t, done)
	if r.err != nil || len(r.batch.Messages) != 1 || r.batch.Messages[0].ID != 3 || r.batch.Gap {
		t.Fatalf("after delete and prune: %+v", r)
	}
	if r.batch.Messages[0].Seq <= first.batch.Cursor {
		t.Fatalf("seq %d not after cursor %d", r.batch.Messages[0].Seq, first.batch.Cursor)
	}
}

// The agent learns how many messages it lost, and the loss clears once it
// acks the answer that reported it.
func TestGetNewMessagesReportsTheLostCount(t *testing.T) {
	fd := waitFeed(t, newFakeClock())
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)
	ctx := context.Background()
	if r := result(t, getNew(ctx, t, cs, map[string]any{"consumer": "c"})); r.err != nil {
		t.Fatal(r.err)
	}
	storeMsg(t, fd, 1)
	storeMsg(t, fd, 2)
	if _, err := fd.Store.Prune(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	r := result(t, getNew(ctx, t, cs, map[string]any{"consumer": "c"}))
	if r.err != nil || !r.batch.Gap || r.batch.Lost != 2 || len(r.batch.Messages) != 0 {
		t.Fatalf("after the prune: %+v", r)
	}
	r = result(t, getNew(ctx, t, cs, map[string]any{"consumer": "c", "ack_cursor": r.batch.Cursor}))
	if r.err != nil || r.batch.Gap || r.batch.Lost != 0 {
		t.Fatalf("after the ack: %+v", r)
	}
}

// dlclient.Ack, which `telegram-mcp ack` runs, acknowledges through the
// real tool: the messages stay gone, and a cursor never delivered is refused.
func TestAckThroughDlclient(t *testing.T) {
	fd := waitFeed(t, newFakeClock())
	cs := connectFeed(t, Policy{MaxDelete: 20}, fd)
	ctx := context.Background()
	storeMsg(t, fd, 1)
	storeMsg(t, fd, 2)
	r := result(t, getNew(ctx, t, cs, map[string]any{"consumer": "c"}))
	if r.err != nil || len(r.batch.Messages) != 2 {
		t.Fatalf("first read: %+v", r)
	}
	if err := dlclient.Ack(ctx, cs, "c", r.batch.Cursor); err != nil {
		t.Fatal(err)
	}
	if r = result(t, getNew(ctx, t, cs, map[string]any{"consumer": "c"})); r.err != nil || len(r.batch.Messages) != 0 {
		t.Fatalf("after the ack: %+v, want nothing", r)
	}
	// Below the stored ack is a no-op, not an error.
	if err := dlclient.Ack(ctx, cs, "c", 1); err != nil {
		t.Fatalf("lower cursor: %v", err)
	}
	if err := dlclient.Ack(ctx, cs, "c", r.batch.Cursor+100); err == nil || !strings.Contains(err.Error(), "never delivered") {
		t.Fatalf("cursor ahead: %v, want a refusal", err)
	}
	if err := dlclient.Ack(ctx, cs, "nobody", 5); err == nil {
		t.Fatal("unknown consumer acked")
	}
}
