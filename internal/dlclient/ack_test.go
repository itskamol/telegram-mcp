package dlclient

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type feedIn struct {
	Consumer    string `json:"consumer,omitempty"`
	AckCursor   int64  `json:"ack_cursor,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
}

type feedOut struct {
	Messages []map[string]any `json:"messages"`
	Cursor   int64            `json:"cursor"`
}

// feedSession connects to a server whose get_new_messages records its
// arguments and answers with a batch (or fails); with noFeed it has none.
func feedSession(t *testing.T, fail error, noFeed bool, got *feedIn) *mcp.ClientSession {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "0"}, nil)
	if noFeed {
		mcp.AddTool(srv, &mcp.Tool{Name: "get_me"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		})
	} else {
		mcp.AddTool(srv, &mcp.Tool{Name: "get_new_messages"}, func(_ context.Context, _ *mcp.CallToolRequest, in feedIn) (*mcp.CallToolResult, feedOut, error) {
			*got = in
			if fail != nil {
				return nil, feedOut{}, fail
			}
			return nil, feedOut{Messages: []map[string]any{{"seq": in.AckCursor + 5}}, Cursor: in.AckCursor + 5}, nil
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

// Ack is get_new_messages with ack_cursor for the consumer, limit 1 (0
// would fetch 50) and no wait; the batch it returns is not its business.
func TestAckCallsGetNewMessages(t *testing.T) {
	var got feedIn
	cs := feedSession(t, nil, false, &got)
	if err := Ack(context.Background(), cs, "pos-group", 1234); err != nil {
		t.Fatal(err)
	}
	if want := (feedIn{Consumer: "pos-group", AckCursor: 1234, Limit: 1}); got != want {
		t.Fatalf("get_new_messages got %+v, want %+v", got, want)
	}
}

func TestAckReturnsTheToolsError(t *testing.T) {
	var got feedIn
	cs := feedSession(t, errors.New("ack_cursor was never delivered to this consumer"), false, &got)
	err := Ack(context.Background(), cs, "pos-group", 99)
	if err == nil || err.Error() != "ack_cursor was never delivered to this consumer" {
		t.Fatalf("err = %v", err)
	}
}

func TestAckWithoutFeed(t *testing.T) {
	cs := feedSession(t, nil, true, nil)
	if err := Ack(context.Background(), cs, "pos-group", 1); !errors.Is(err, ErrNoFeed) {
		t.Fatalf("err = %v, want ErrNoFeed", err)
	}
}
