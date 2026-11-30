package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
	cs, _ := fakeSessionAudit(t, fake, p)
	return cs
}

// fakeSessionAudit is fakeSession that also returns the audit log's path.
func fakeSessionAudit(t *testing.T, fake *teletest.Telegram, p Policy) (*mcp.ClientSession, string) {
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
	logPath := filepath.Join(t.TempDir(), "audit.log")
	log, err := audit.Open(logPath, "test")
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
	return cs, logPath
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

// fakeForum is a supergroup with topics, -1001889276137 to the tools.
var fakeForum = &tg.Channel{ID: 1889276137, AccessHash: 9, Title: "Team", Megagroup: true, Forum: true}

func TestListMessagesThroughTool(t *testing.T) {
	fake := teletest.New(fakeSelf)
	fake.AddUser(fakeAli)
	fake.AddChat(fakeForum)
	in := &tg.PeerChannel{ChannelID: fakeForum.ID}
	fake.AddMessage(&tg.Message{ID: 10, PeerID: in, FromID: &tg.PeerUser{UserID: fakeAli.ID}, Message: "in General", Date: 1_700_000_000})
	fake.AddMessage(&tg.Message{ID: 11, PeerID: in, FromID: &tg.PeerUser{UserID: fakeSelf.ID}, Out: true,
		Message: "topic start, edited", Date: 1_700_000_100, EditDate: 1_700_000_200,
		ReplyTo: &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 5}})
	fake.AddMessage(&tg.Message{ID: 12, PeerID: in, FromID: &tg.PeerUser{UserID: fakeAli.ID},
		Message: "forwarded reply", Date: 1_700_000_300,
		ReplyTo: &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 11, ReplyToTopID: 5},
		FwdFrom: tg.MessageFwdHeader{FromName: "Somebody", Date: 1_600_000_000}})
	cs := fakeSession(t, fake, Policy{MaxDelete: 20})

	type page struct {
		Messages     []toolMessage `json:"messages"`
		HasMore      bool          `json:"has_more"`
		NextOffsetID int           `json:"next_offset_id"`
	}
	first := callTool[page](t, cs, "list_messages", map[string]any{"chat": -1001889276137, "limit": 2})
	want := []toolMessage{
		{ID: 12, ChatID: -1001889276137, FromID: 200, FromName: "Ali Valiyev", Text: "forwarded reply", ReplyTo: 11, TopicID: 5, Forwarded: true},
		{ID: 11, ChatID: -1001889276137, FromID: 100, FromName: "Me", Text: "topic start, edited", TopicID: 5, Edited: true},
	}
	if !slices.Equal(first.Messages, want) || !first.HasMore || first.NextOffsetID != 11 {
		t.Errorf("first page = %+v\nwant messages %+v, has_more, next_offset_id 11", first, want)
	}

	rest := callTool[page](t, cs, "list_messages", map[string]any{"chat": -1001889276137, "limit": 2, "offset_id": 11})
	want = []toolMessage{{ID: 10, ChatID: -1001889276137, FromID: 200, FromName: "Ali Valiyev", Text: "in General"}}
	if !slices.Equal(rest.Messages, want) || rest.HasMore {
		t.Errorf("second page = %+v, want %+v and no more", rest, want)
	}
}

func TestSendMessageThroughTool(t *testing.T) {
	fake := teletest.New(fakeSelf)
	fake.AddChat(fakeForum)
	fake.AddMessage(&tg.Message{ID: 41, PeerID: &tg.PeerChannel{ChannelID: fakeForum.ID}, Message: "question"})
	cs := fakeSession(t, fake, Policy{MaxDelete: 20})

	got := callTool[toolSent](t, cs, "send_message", map[string]any{"chat": "-1001889276137", "text": "answer", "reply_to": 41})
	if got.ChatID != -1001889276137 || got.MessageID != 42 {
		t.Errorf("send_message = %+v, want chat -1001889276137, message 42", got)
	}

	reqs := teletest.Recorded[*tg.MessagesSendMessageRequest](fake)
	if len(reqs) != 1 {
		t.Fatalf("%d sends recorded, want 1", len(reqs))
	}
	req := reqs[0]
	if p, ok := req.Peer.(*tg.InputPeerChannel); !ok || p.ChannelID != 1889276137 || p.AccessHash != 9 {
		t.Errorf("peer = %#v, want the forum with its access hash", req.Peer)
	}
	if req.Message != "answer" {
		t.Errorf("text = %q", req.Message)
	}
	if r, ok := req.ReplyTo.(*tg.InputReplyToMessage); !ok || r.ReplyToMsgID != 41 || r.TopMsgID != 0 {
		t.Errorf("reply_to = %#v, want message 41", req.ReplyTo)
	}

	// The sent message is in the chat now.
	echo := callTool[toolMessage](t, cs, "get_message", map[string]any{"chat": -1001889276137, "message_id": 42})
	if echo.Text != "answer" || echo.ReplyTo != 41 || echo.FromID != 100 {
		t.Errorf("sent message reads back as %+v", echo)
	}
}

// toolSent is send_message's and send_file's answer.
type toolSent struct {
	ChatID    int64 `json:"chat_id"`
	MessageID int   `json:"message_id"`
}

func TestForwardMessagesThroughTool(t *testing.T) {
	fake := teletest.New(fakeSelf)
	fake.AddUser(fakeAli)
	fake.AddChat(fakeForum)
	fake.AddMessage(&tg.Message{ID: 12, PeerID: &tg.PeerChannel{ChannelID: fakeForum.ID}, FromID: &tg.PeerUser{UserID: fakeAli.ID}, Message: "keep this"})
	fake.AddMessage(&tg.Message{ID: 7, PeerID: &tg.PeerUser{UserID: fakeSelf.ID}, Message: "older note"})
	cs := fakeSession(t, fake, Policy{MaxDelete: 20})

	type forwarded struct {
		ToChatID   int64 `json:"to_chat_id"`
		MessageIDs []int `json:"message_ids"`
	}
	got := callTool[forwarded](t, cs, "forward_messages", map[string]any{"from_chat": -1001889276137, "message_ids": []int{12}, "to_chat": "me"})
	if got.ToChatID != 100 || !slices.Equal(got.MessageIDs, []int{8}) {
		t.Errorf("forward_messages = %+v, want message 8 in chat 100", got)
	}
	reqs := teletest.Recorded[*tg.MessagesForwardMessagesRequest](fake)
	if len(reqs) != 1 || !slices.Equal(reqs[0].ID, []int{12}) {
		t.Fatalf("forwards recorded = %+v, want one of message 12", reqs)
	}
	if p, ok := reqs[0].FromPeer.(*tg.InputPeerChannel); !ok || p.ChannelID != 1889276137 {
		t.Errorf("from = %#v", reqs[0].FromPeer)
	}
	if _, ok := reqs[0].ToPeer.(*tg.InputPeerSelf); !ok {
		t.Errorf("to = %#v, want Saved Messages", reqs[0].ToPeer)
	}
	echo := callTool[toolMessage](t, cs, "get_message", map[string]any{"chat": "me", "message_id": 8})
	if echo.Text != "keep this" || !echo.Forwarded {
		t.Errorf("forwarded message reads back as %+v", echo)
	}
}

func TestSendFileThroughTool(t *testing.T) {
	root := t.TempDir()
	content := []byte("meeting at ten\n")
	if err := os.WriteFile(filepath.Join(root, "note.txt"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	fake := teletest.New(fakeSelf)
	cs := fakeSession(t, fake, Policy{MaxDelete: 20, AllowedRoots: []string{root}, MaxUpload: 1 << 20})

	got := callTool[toolSent](t, cs, "send_file", map[string]any{"chat": "me", "path": "note.txt", "caption": "notes"})
	if got.ChatID != 100 || got.MessageID != 1 {
		t.Errorf("send_file = %+v, want message 1 in chat 100", got)
	}
	parts := teletest.Recorded[*tg.UploadSaveFilePartRequest](fake)
	if len(parts) != 1 {
		t.Fatalf("%d parts uploaded, want 1", len(parts))
	}
	if up := fake.Uploaded(parts[0].FileID); !bytes.Equal(up, content) {
		t.Errorf("uploaded %q, want %q", up, content)
	}
	media := teletest.Recorded[*tg.MessagesSendMediaRequest](fake)
	if len(media) != 1 || media[0].Message != "notes" {
		t.Fatalf("sendMedia recorded = %+v, want one with the caption", media)
	}
	doc, ok := media[0].Media.(*tg.InputMediaUploadedDocument)
	if !ok || doc.MimeType != "text/plain" {
		t.Fatalf("media = %#v, want a text/plain document", media[0].Media)
	}
	if f, ok := doc.File.(*tg.InputFile); !ok || f.ID != parts[0].FileID || f.Name != "note.txt" {
		t.Errorf("file = %#v, want the uploaded note.txt", doc.File)
	}
}
