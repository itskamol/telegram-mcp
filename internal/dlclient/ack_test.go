package dlclient

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ackIn struct {
	Consumer  string `json:"consumer,omitempty"`
	AckCursor int64  `json:"ack_cursor,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Wait      int    `json:"wait_seconds,omitempty"`
}

// ackSession connects to a server with a get_new_messages that records its
// arguments and fails with fail; with noFeed the server has none.
func ackSession(t *testing.T, fail error, noFeed bool, got *[]ackIn) *mcp.ClientSession {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "0"}, nil)
	if noFeed {
		mcp.AddTool(srv, &mcp.Tool{Name: "get_me"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		})
	} else {
		mcp.AddTool(srv, &mcp.Tool{Name: "get_new_messages"}, func(_ context.Context, _ *mcp.CallToolRequest, a ackIn) (*mcp.CallToolResult, map[string]any, error) {
			*got = append(*got, a)
			return nil, map[string]any{"messages": []any{}, "cursor": a.AckCursor}, fail
		})
	}
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// Ack is the ack-only get_new_messages call: consumer and ack_cursor, no
// wait, at most one message back.
func TestAckCallsGetNewMessages(t *testing.T) {
	var got []ackIn
	cs := ackSession(t, nil, false, &got)
	if err := Ack(context.Background(), cs, "pos", 42); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (ackIn{Consumer: "pos", AckCursor: 42, Limit: 1}) {
		t.Fatalf("get_new_messages called with %+v, want consumer pos, ack_cursor 42, limit 1, no wait", got)
	}
}

// The server's refusal reaches the caller as it was written.
func TestAckReturnsTheServersRefusal(t *testing.T) {
	var got []ackIn
	cs := ackSession(t, errors.New("ack_cursor was never delivered to this consumer"), false, &got)
	err := Ack(context.Background(), cs, "pos", 99)
	if err == nil || !strings.Contains(err.Error(), "never delivered") {
		t.Fatalf("Ack = %v, want the server's message", err)
	}
}

// A server that watches no chat has no get_new_messages.
func TestAckWithoutAFeed(t *testing.T) {
	cs := ackSession(t, nil, true, nil)
	if err := Ack(context.Background(), cs, "pos", 1); !errors.Is(err, ErrNoFeed) {
		t.Fatalf("Ack = %v, want ErrNoFeed", err)
	}
}
