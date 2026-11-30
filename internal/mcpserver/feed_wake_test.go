package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
