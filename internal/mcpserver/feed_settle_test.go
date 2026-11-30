package mcpserver

import (
	"strings"
	"testing"
	"time"

	"github.com/itskamol/telegram-mcp-go/internal/feed"
)

// settle_seconds reaches the wait: a mention arms the settle, a quiet
// follow-up re-arms it, and both come back in one batch.
func TestSettleSecondsCollectsTheBurst(t *testing.T) {
	fd, clock, cs := addressedFeed(t)
	done := waitNew(t, cs, map[string]any{"consumer": "c", "wait_seconds": 10, "settle_seconds": 3})
	if d := armed(t, clock); d != 10*time.Second {
		t.Fatalf("wait armed for %v, want 10s", d)
	}
	groupMsg(t, fd, 1, 11, feed.Record{MentionsMe: true})
	if d := armed(t, clock); d != 3*time.Second {
		t.Fatalf("settle armed for %v, want 3s", d)
	}
	groupMsg(t, fd, 2, 12, feed.Record{})
	if d := armed(t, clock); d != 3*time.Second {
		t.Fatalf("quiet follow-up re-armed the settle for %v, want 3s", d)
	}
	clock.fire <- time.Time{}
	b := wakeResult(t, done)
	if len(b.Messages) != 2 || !b.Messages[0].Wakes || b.Messages[1].Wakes {
		t.Fatalf("got %+v, want the mention and the quiet follow-up", b)
	}
}

func TestSettleSecondsWithoutWaitIsRefused(t *testing.T) {
	_, _, cs := addressedFeed(t)
	if _, errText := filterCall(t, cs, "get_new_messages", map[string]any{"consumer": "c", "settle_seconds": 3}); !strings.Contains(errText, "settle_seconds needs wait_seconds") {
		t.Fatalf("got %q, want a refusal", errText)
	}
}

func TestGetNewMessagesDescribesSettle(t *testing.T) {
	tools := toolNames(t, connectFeed(t, Policy{MaxDelete: 20}, newFeed(t)))
	if !strings.Contains(tools["get_new_messages"].Description, "settle_seconds") {
		t.Error("get_new_messages description does not mention settle_seconds")
	}
}
