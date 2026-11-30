package mcpserver

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/tele/teletest"
)

// send_file with inline content: the agent's text goes out as a file,
// with nothing read from disk.

func TestSendFileInlineContent(t *testing.T) {
	fake := teletest.New(fakeSelf)
	// No allowed_roots: inline content reads nothing from disk.
	cs, logPath := fakeSessionAudit(t, fake, Policy{MaxDelete: 20, MaxUpload: 50 << 20})

	content := "name,score\nali,7\n"
	got := callTool[toolSent](t, cs, "send_file", map[string]any{
		"chat": "me", "content": content, "file_name": "../reports/scores.csv", "caption": "scores"})
	if got.ChatID != 100 || got.MessageID != 1 {
		t.Errorf("send_file = %+v, want message 1 in chat 100", got)
	}
	parts := teletest.Recorded[*tg.UploadSaveFilePartRequest](fake)
	if len(parts) != 1 {
		t.Fatalf("%d parts uploaded, want 1", len(parts))
	}
	if up := fake.Uploaded(parts[0].FileID); !bytes.Equal(up, []byte(content)) {
		t.Errorf("uploaded %q, want %q", up, content)
	}
	media := teletest.Recorded[*tg.MessagesSendMediaRequest](fake)
	if len(media) != 1 || media[0].Message != "scores" {
		t.Fatalf("sendMedia recorded = %+v, want one with the caption", media)
	}
	doc, ok := media[0].Media.(*tg.InputMediaUploadedDocument)
	if !ok || doc.MimeType != "text/csv" {
		t.Fatalf("media = %#v, want a text/csv document", media[0].Media)
	}
	if f, ok := doc.File.(*tg.InputFile); !ok || f.Name != "scores.csv" {
		t.Errorf("file = %#v, want scores.csv", doc.File)
	}
	if len(doc.Attributes) != 1 || doc.Attributes[0].(*tg.DocumentAttributeFilename).FileName != "scores.csv" {
		t.Errorf("attributes = %#v, want file name scores.csv", doc.Attributes)
	}

	// The audit line has the name and size, never the content.
	lines := auditFile(t, logPath, "send_file")
	if len(lines) != 1 || !strings.Contains(lines[0], `"file_name":"scores.csv"`) || !strings.Contains(lines[0], `"size":17`) ||
		strings.Contains(lines[0], "ali,7") || strings.Contains(lines[0], `"path"`) {
		t.Errorf("audit = %q, want one line with file_name scores.csv and size 17, without the content", lines)
	}

	// A retry with the same key is answered with the first message.
	again := map[string]any{"chat": "me", "content": "retry", "file_name": "a.txt", "idempotency_key": "k1"}
	first := callTool[toolSent](t, cs, "send_file", again)
	second := callTool[toolSent](t, cs, "send_file", again)
	if first.MessageID != 2 || second.MessageID != 2 {
		t.Errorf("retry answered %+v then %+v, want message 2 both times", first, second)
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_message",
		Arguments: map[string]any{"chat": "me", "message_id": 3}})
	if err != nil || !res.IsError {
		t.Errorf("message 3 exists after a retry: %v %v", res, err)
	}

	// Inline content is text, so an image name still sends a document.
	callTool[toolSent](t, cs, "send_file", map[string]any{"chat": "me", "content": "not a picture", "file_name": "chart.png"})
	media = teletest.Recorded[*tg.MessagesSendMediaRequest](fake)
	if _, ok := media[len(media)-1].Media.(*tg.InputMediaUploadedDocument); !ok {
		t.Errorf("chart.png sent as %T, want a document", media[len(media)-1].Media)
	}
}

// auditFile returns the lines of the audit log at path written by tool.
func auditFile(t *testing.T, path, tool string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.Contains(l, `"tool":"`+tool+`"`) {
			out = append(out, l)
		}
	}
	return out
}

func TestSendFileInlineOutsideAllowlist(t *testing.T) {
	fake := teletest.New(fakeSelf)
	cs := fakeSession(t, fake, Policy{MaxDelete: 20, MaxUpload: 50 << 20, AllowedChatIDs: []int64{42}})
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "send_file",
		Arguments: map[string]any{"chat": "me", "content": "secret plan", "file_name": "plan.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "allowed_chat_ids") {
		t.Fatalf("send to chat 100 = %+v, want an allowlist refusal", res.Content)
	}
	if n := len(teletest.Recorded[*tg.UploadSaveFilePartRequest](fake)) + len(teletest.Recorded[*tg.MessagesSendMediaRequest](fake)); n != 0 {
		t.Errorf("%d upload or send requests, want none", n)
	}
}

// Every refusal happens before any Telegram call: the service is nil.
func TestSendFileInlineGuards(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ok.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, Policy{AllowedRoots: []string{root}, MaxUpload: 4 << 20, MaxDelete: 20})
	cases := []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"chat": "me", "path": "ok.txt", "content": "x", "file_name": "a.txt"}, "not both"},
		{map[string]any{"chat": "me"}, "path or content is required"},
		{map[string]any{"chat": "me", "file_name": "a.txt"}, "path or content is required"},
		{map[string]any{"chat": "me", "content": "x"}, "file_name is required"},
		{map[string]any{"chat": "me", "content": strings.Repeat("x", 1<<20+1), "file_name": "a.txt"}, "1 MB"},
		{map[string]any{"chat": "me", "content": "x", "file_name": "/"}, "no name left"},
		{map[string]any{"chat": "me", "content": "x", "file_name": "notes/  "}, "no name left"},
		{map[string]any{"chat": "me", "content": "x", "file_name": "docs/.."}, "no name left"},
		{map[string]any{"chat": "me", "content": "x", "file_name": `C:\tmp\..`}, "no name left"},
	}
	for _, c := range cases {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "send_file", Arguments: c.args})
		if err != nil {
			t.Errorf("%v: protocol error %v", c.args["file_name"], err)
			continue
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if !res.IsError || !strings.Contains(text, c.want) {
			t.Errorf("%v: IsError=%v %q, want %q", c.args, res.IsError, text, c.want)
		}
	}

	// JSON cannot carry invalid UTF-8 to the tool, so this goes to the handler.
	s := &Server{policy: Policy{MaxUpload: 4 << 20}}
	_, _, err := s.sendFile(context.Background(), nil, sendFileIn{Chat: "me", Content: "ok \xff", FileName: "a.txt"})
	if err == nil || !strings.Contains(err.Error(), "not valid UTF-8") {
		t.Errorf("invalid UTF-8: %v, want a refusal saying why", err)
	}
}
