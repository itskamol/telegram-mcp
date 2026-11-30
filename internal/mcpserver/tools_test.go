package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/audit"
	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
	"github.com/itskamol/telegram-mcp-go/internal/tele/teletest"
)

// Tool tests past validation: the tools run through an in-memory MCP
// session against a real tele.Service whose Telegram is a teletest fake.

// fakeSession serves the tools over fake with a temp peer cache.
func fakeSession(t *testing.T, fake *teletest.Telegram, p Policy) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc, err := tele.NewService(ctx, tg.NewClient(fake), storage.NewPeers(db, "test"), fake.Self())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })

	st, ct := mcp.NewInMemoryTransports()
	if _, err := New(svc, p, log, "test", nil, nil).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// callTool calls a tool that must succeed and decodes its answer into T.
func callTool[T any](t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) T {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("%s: %s", name, res.Content[0].(*mcp.TextContent).Text)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s answer %s: %v", name, b, err)
	}
	return out
}

// toolMessage is a tool's message as JSON, by the field names agents read.
type toolMessage struct {
	ID        int    `json:"id"`
	ChatID    int64  `json:"chat_id"`
	FromID    int64  `json:"from_id"`
	FromName  string `json:"from_name"`
	Text      string `json:"text"`
	ReplyTo   int    `json:"reply_to"`
	TopicID   int    `json:"topic_id"`
	Edited    bool   `json:"edited"`
	Forwarded bool   `json:"forwarded"`
}

var (
	fakeSelf = &tg.User{ID: 100, AccessHash: 1, FirstName: "Me", Self: true}
	fakeAli  = &tg.User{ID: 200, AccessHash: 2, FirstName: "Ali", LastName: "Valiyev"}
)

func TestGetMessageThroughTool(t *testing.T) {
	fake := teletest.New(fakeSelf)
	fake.AddUser(fakeAli)
	fake.AddMessage(&tg.Message{ID: 7, PeerID: &tg.PeerUser{UserID: fakeSelf.ID}, FromID: &tg.PeerUser{UserID: fakeAli.ID},
		Message: "note to self", Date: 1_700_000_000})
	cs := fakeSession(t, fake, Policy{MaxDelete: 20})

	got := callTool[toolMessage](t, cs, "get_message", map[string]any{"chat": "me", "message_id": 7})
	if got.ID != 7 || got.ChatID != 100 || got.FromID != 200 || got.FromName != "Ali Valiyev" || got.Text != "note to self" {
		t.Errorf("get_message = %+v", got)
	}

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_message",
		Arguments: map[string]any{"chat": "me", "message_id": 8}})
	if err != nil || !res.IsError {
		t.Fatalf("missing id: %v %v, want a tool error", res, err)
	}
}
