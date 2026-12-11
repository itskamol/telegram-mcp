package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/audit"
)

// connect runs the server in memory. The Telegram service is nil: these
// tests only cover what happens before any Telegram call.
func connect(t *testing.T, p Policy) *mcp.ClientSession {
	t.Helper()
	return connectFeed(t, p, nil)
}

// connectFeed is connect with a watch buffer, which adds the feed tools.
func connectFeed(t *testing.T, p Policy, fd *Feed) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	log, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })

	st, ct := mcp.NewInMemoryTransports()
	srv := New(nil, p, log, "test", fd, nil)
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func toolNames(t *testing.T, cs *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*mcp.Tool{}
	for _, tl := range res.Tools {
		out[tl.Name] = tl
	}
	return out
}

var (
	readTools  = []string{"get_me", "list_chats", "resolve_username", "search_contacts", "list_messages", "get_message", "search_messages", "list_topics", "get_media_info", "view_photo"}
	writeTools = []string{"send_message", "send_file", "forward_messages", "edit_message", "delete_messages", "mark_chat_read", "save_draft"}
)

func TestToolList(t *testing.T) {
	tools := toolNames(t, connect(t, Policy{MaxDelete: 20}))
	if len(tools) != 18 {
		t.Fatalf("got %d tools, want 18", len(tools))
	}
	if dl := tools["download_media"]; dl == nil || dl.Annotations.ReadOnlyHint || *dl.Annotations.DestructiveHint {
		t.Error("download_media missing or mis-annotated")
	}
	for _, n := range readTools {
		if tl := tools[n]; tl == nil || !tl.Annotations.ReadOnlyHint {
			t.Errorf("%s missing or not read-only", n)
		}
	}
	for _, n := range writeTools {
		tl := tools[n]
		if tl == nil || tl.Annotations.ReadOnlyHint {
			t.Errorf("%s missing or marked read-only", n)
			continue
		}
		destructive := n == "edit_message" || n == "delete_messages" || n == "save_draft"
		if *tl.Annotations.DestructiveHint != destructive {
			t.Errorf("%s destructiveHint = %v", n, *tl.Annotations.DestructiveHint)
		}
	}
}

func TestReadOnlyHidesWriteTools(t *testing.T) {
	tools := toolNames(t, connect(t, Policy{ReadOnly: true, MaxDelete: 20}))
	for _, n := range writeTools {
		if tools[n] != nil {
			t.Errorf("%s registered in read-only mode", n)
		}
	}
	// download_media only writes to local disk, so read-only keeps it.
	if len(tools) != len(readTools)+1 || tools["download_media"] == nil {
		t.Fatalf("got %d tools, want read tools + download_media", len(tools))
	}
}

func TestValidationBeforeTelegram(t *testing.T) {
	cs := connect(t, Policy{MaxDelete: 2, AllowedRoots: []string{t.TempDir()}})
	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"send_message", map[string]any{"chat": "me", "text": "  "}, "text is empty"},
		{"send_message", map[string]any{"chat": "me", "text": strings.Repeat("x", 4097)}, "4096"},
		{"edit_message", map[string]any{"chat": "me", "text": "hi"}, "message_id"},
		{"delete_messages", map[string]any{"chat": "me", "message_ids": []int{1, 2, 3}}, "at most 2"},
		{"delete_messages", map[string]any{"chat": "me", "message_ids": []int{}}, "empty"},
		{"forward_messages", map[string]any{"from_chat": "me", "to_chat": "me", "message_ids": []int{}}, "1 to 100"},
		{"search_messages", map[string]any{"chat": "me", "query": ""}, "query is empty"},
		{"download_media", map[string]any{"chat": "me", "message_id": 1, "dir": "../../etc"}, "outside allowed_roots"},
		{"download_media", map[string]any{"chat": "me", "message_id": 1, "dir": "/etc"}, "outside allowed_roots"},
		{"view_photo", map[string]any{"chat": "me", "message_id": 0}, "message_id is required"},
		{"get_message", map[string]any{"chat": "me", "message_id": 0}, "message_id is required"},
		{"mark_chat_read", map[string]any{"chat": "me", "max_id": -1}, "max_id"},
		{"save_draft", map[string]any{"chat": "me", "text": " "}, "text is empty"},
		{"save_draft", map[string]any{"chat": "me", "text": "hi", "mode": "merge"}, "mode must be"},
		{"save_draft", map[string]any{"chat": "me", "text": "hi", "mode": "clear"}, "takes no text"},
		{"save_draft", map[string]any{"chat": "me", "text": strings.Repeat("x", 4097), "mode": "append"}, "4096"},
		{"send_message", map[string]any{"chat": "me", "text": "hi", "parse_mode": "rich"}, "parse_mode must be"},
		// The limit counts the text after markup is removed.
		{"send_message", map[string]any{"chat": "me", "parse_mode": "markdown", "text": "**" + strings.Repeat("x", 4097) + "**"}, "4096"},
		// A numeric chat id passes the schema; the empty text is what fails.
		{"send_message", map[string]any{"chat": -1001234567890, "text": " "}, "text is empty"},
		{"send_message", map[string]any{"chat": 1.5, "text": "hi"}, "chat"},
		{"send_message", map[string]any{"chat": true, "text": "hi"}, "chat"},
		{"send_message", map[string]any{"chat": "me", "text": "<b>x</i>", "parse_mode": "html"}, "invalid HTML"},
		{"edit_message", map[string]any{"chat": "me", "message_id": 5, "text": "<b> </b>", "parse_mode": "html"}, "text is empty"},
		// The 4096 limit applies to the text after tags are removed.
		{"send_message", map[string]any{"chat": "me", "parse_mode": "html", "text": "<b>" + strings.Repeat("x", 4097) + "</b>"}, "4096"},
	}
	for _, c := range cases {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil {
			t.Errorf("%s: protocol error %v", c.tool, err)
			continue
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if !res.IsError || !strings.Contains(text, c.want) {
			t.Errorf("%s %v: IsError=%v %q, want error containing %q", c.tool, c.args, res.IsError, text, c.want)
		}
	}
}

func TestAllowlist(t *testing.T) {
	open := Policy{}
	if !open.allows(-1001) {
		t.Fatal("empty allowlist blocks")
	}
	p := Policy{AllowedChatIDs: []int64{42, -1001234}}
	if !p.allows(42) || !p.allows(-1001234) || p.allows(43) {
		t.Fatal("allowlist mismatch")
	}
	if !slices.Equal(p.AllowedChatIDs, []int64{42, -1001234}) {
		t.Fatal("allowlist mutated")
	}
}

func TestSendFileGuards(t *testing.T) {
	root := t.TempDir()
	write := func(name string, size int) {
		t.Helper()
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ok.jpg", 10)
	write("empty.txt", 0)
	write("big.bin", 2048)
	write(".env", 10)
	cs := connect(t, Policy{AllowedRoots: []string{root}, MaxUpload: 1024, MaxDelete: 20})

	cases := []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"chat": "me", "path": "/etc/passwd"}, "outside allowed_roots"},
		{map[string]any{"chat": "me", "path": "../../etc/passwd"}, "outside allowed_roots"},
		{map[string]any{"chat": "me", "path": ".env"}, "outside allowed_roots"},
		{map[string]any{"chat": "me", "path": "missing.jpg"}, "does not exist"},
		{map[string]any{"chat": "me", "path": "empty.txt"}, "empty"},
		{map[string]any{"chat": "me", "path": "big.bin"}, "max_upload_mb"},
		{map[string]any{"chat": "me", "path": "ok.jpg", "caption": strings.Repeat("x", 1025)}, "1024"},
		{map[string]any{"chat": "me", "path": "ok.jpg", "caption": "<b>x</i>", "parse_mode": "html"}, "invalid HTML"},
	}
	for _, c := range cases {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "send_file", Arguments: c.args})
		if err != nil {
			t.Errorf("%v: protocol error %v", c.args["path"], err)
			continue
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if !res.IsError || !strings.Contains(text, c.want) {
			t.Errorf("%v: IsError=%v %q, want %q", c.args["path"], res.IsError, text, c.want)
		}
	}
}
