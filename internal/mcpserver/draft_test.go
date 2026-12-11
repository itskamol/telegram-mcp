package mcpserver

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/tele/teletest"
)

// toolDraft is save_draft's answer.
type toolDraft struct {
	ChatID        int64  `json:"chat_id"`
	Unchanged     bool   `json:"unchanged"`
	Draft         string `json:"draft"`
	PreviousDraft string `json:"previous_draft"`
}

var aliPeer = &tg.PeerUser{UserID: 200}

// callToolErr calls a tool that must fail and returns its error text.
func callToolErr(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error %v", name, err)
	}
	if !res.IsError {
		t.Fatalf("%s succeeded, want an error", name)
	}
	return res.Content[0].(*mcp.TextContent).Text
}

func draftSession(t *testing.T) (*teletest.Telegram, *mcp.ClientSession) {
	t.Helper()
	fake := teletest.New(fakeSelf)
	fake.AddUser(fakeAli)
	return fake, fakeSession(t, fake, Policy{MaxDelete: 20})
}

func TestSaveDraftIntoEmptyChatSendsNothing(t *testing.T) {
	fake, cs := draftSession(t)
	got := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "**salom**", "parse_mode": "markdown", "reply_to": 7})
	if got != (toolDraft{ChatID: 200, Draft: "salom"}) {
		t.Errorf("save_draft = %+v", got)
	}
	d := fake.Draft(aliPeer, 0)
	if d == nil || d.Message != "salom" || len(d.Entities) != 1 {
		t.Fatalf("draft = %+v, want salom with its bold", d)
	}
	if r, ok := d.ReplyTo.(*tg.InputReplyToMessage); !ok || r.ReplyToMsgID != 7 || r.TopMsgID != 0 {
		t.Errorf("draft reply_to = %#v, want message 7", d.ReplyTo)
	}
	if n := len(teletest.Recorded[*tg.MessagesSendMessageRequest](fake)); n != 0 {
		t.Errorf("%d messages sent, want none", n)
	}

	// The same call again is a retry: nothing is saved twice.
	again := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "**salom**", "parse_mode": "markdown"})
	if !again.Unchanged || again.Draft != "salom" || again.PreviousDraft != "salom" {
		t.Errorf("retry = %+v, want unchanged", again)
	}
	if n := len(teletest.Recorded[*tg.MessagesSaveDraftRequest](fake)); n != 1 {
		t.Errorf("%d saves, want 1", n)
	}
}

func TestSaveDraftKeepsTheUsersTypingByDefault(t *testing.T) {
	fake, cs := draftSession(t)
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: "ertaga uchrashamiz", Date: 1})

	msg := callToolErr(t, cs, "save_draft", map[string]any{"chat": 200, "text": "new"})
	if !strings.Contains(msg, "ertaga uchrashamiz") || !strings.Contains(msg, "mode replace") {
		t.Errorf("error = %q, want the existing draft and how to replace it", msg)
	}
	if d := fake.Draft(aliPeer, 0); d.Message != "ertaga uchrashamiz" {
		t.Errorf("draft changed to %q", d.Message)
	}
	if n := len(teletest.Recorded[*tg.MessagesSaveDraftRequest](fake)); n != 0 {
		t.Errorf("%d saves, want none", n)
	}
}

func TestSaveDraftReplace(t *testing.T) {
	fake, cs := draftSession(t)
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: "old", Date: 1,
		ReplyTo: &tg.InputReplyToMessage{ReplyToMsgID: 3}})

	got := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "new", "mode": "replace"})
	if got.Unchanged || got.Draft != "new" || got.PreviousDraft != "old" {
		t.Errorf("replace = %+v", got)
	}
	if d := fake.Draft(aliPeer, 0); d.Message != "new" || d.ReplyTo != nil {
		t.Errorf("draft = %+v, want new without the old reply", d)
	}

	// The same text again is saved again: it may carry another reply.
	again := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "new", "mode": "replace", "reply_to": 4})
	if again.Unchanged {
		t.Errorf("replace with a new reply = %+v, want saved", again)
	}
	if r, ok := fake.Draft(aliPeer, 0).ReplyTo.(*tg.InputReplyToMessage); !ok || r.ReplyToMsgID != 4 {
		t.Errorf("reply_to = %#v, want 4", fake.Draft(aliPeer, 0).ReplyTo)
	}
}

func TestSaveDraftLinkPreviewIsNotAnAttachment(t *testing.T) {
	fake, cs := draftSession(t)
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: "see https://example.com", Date: 1,
		Media: &tg.InputMediaWebPage{URL: "https://example.com"}})
	got := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "ok", "mode": "append"})
	if got.Draft != "see https://example.com\nok" {
		t.Errorf("append to a draft with a link = %+v", got)
	}
}

func TestSaveDraftAppendKeepsTheWholeReplyAndMentions(t *testing.T) {
	fake, cs := draftSession(t)
	reply := &tg.InputReplyToMessage{ReplyToMsgID: 9, QuoteText: "q", ReplyToPeerID: &tg.InputPeerSelf{}}
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: "Ali", Date: 1, ReplyTo: reply,
		Entities: []tg.MessageEntityClass{&tg.MessageEntityMentionName{Offset: 0, Length: 3, UserID: 200}}})

	callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "rahmat", "mode": "append"})
	d := fake.Draft(aliPeer, 0)
	r, ok := d.ReplyTo.(*tg.InputReplyToMessage)
	if !ok || r.ReplyToMsgID != 9 || r.QuoteText != "q" || r.ReplyToPeerID == nil {
		t.Errorf("reply_to = %#v, want the old reply with its quote and peer", d.ReplyTo)
	}
	if len(d.Entities) != 1 {
		t.Fatalf("entities = %#v", d.Entities)
	}
	if m, ok := d.Entities[0].(*tg.InputMessageEntityMentionName); !ok || m.Length != 3 {
		t.Errorf("mention = %#v, want it in the input form Telegram accepts", d.Entities[0])
	}
}

func TestSaveDraftAppendOnlyMatchesAWholeLastLine(t *testing.T) {
	fake, cs := draftSession(t)
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: "Salom, rahmat", Date: 1})
	got := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "rahmat", "mode": "append"})
	if got.Unchanged || got.Draft != "Salom, rahmat\nrahmat" {
		t.Errorf("append = %+v, want the text added", got)
	}
}

func TestSaveDraftAppend(t *testing.T) {
	fake, cs := draftSession(t)
	// "😀" is two UTF-16 code units, so the new bold starts at 4, not 3.
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: "😀 a", Date: 1,
		Entities: []tg.MessageEntityClass{&tg.MessageEntityItalic{Offset: 3, Length: 1}},
		ReplyTo:  &tg.InputReplyToMessage{ReplyToMsgID: 9}})

	got := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "**b**", "parse_mode": "markdown", "mode": "append"})
	if got.Draft != "😀 a\nb" || got.PreviousDraft != "😀 a" {
		t.Errorf("append = %+v", got)
	}
	d := fake.Draft(aliPeer, 0)
	if d.Message != "😀 a\nb" || len(d.Entities) != 2 {
		t.Fatalf("draft = %+v", d)
	}
	if i, ok := d.Entities[0].(*tg.MessageEntityItalic); !ok || i.Offset != 3 {
		t.Errorf("old entity = %#v, want italic at 3", d.Entities[0])
	}
	if b, ok := d.Entities[1].(*tg.MessageEntityBold); !ok || b.Offset != 5 || b.Length != 1 {
		t.Errorf("new entity = %#v, want bold at 5 (UTF-16)", d.Entities[1])
	}
	if r, ok := d.ReplyTo.(*tg.InputReplyToMessage); !ok || r.ReplyToMsgID != 9 {
		t.Errorf("reply_to = %#v, want the old draft's 9", d.ReplyTo)
	}

	// A retry after a timeout finds the text already at the end.
	again := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "b", "mode": "append"})
	if !again.Unchanged || fake.Draft(aliPeer, 0).Message != "😀 a\nb" {
		t.Errorf("retry = %+v, draft %q", again, fake.Draft(aliPeer, 0).Message)
	}
}

func TestSaveDraftAppendPastTheLimitSavesNothing(t *testing.T) {
	fake, cs := draftSession(t)
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: strings.Repeat("x", 4000), Date: 1})
	msg := callToolErr(t, cs, "save_draft", map[string]any{"chat": 200, "text": strings.Repeat("y", 100), "mode": "append"})
	if !strings.Contains(msg, "4101") || !strings.Contains(msg, "nothing was saved") {
		t.Errorf("error = %q", msg)
	}
	if n := len(teletest.Recorded[*tg.MessagesSaveDraftRequest](fake)); n != 0 {
		t.Errorf("%d saves, want none", n)
	}
}

func TestSaveDraftNeverDropsAnAttachment(t *testing.T) {
	fake, cs := draftSession(t)
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: "caption", Date: 1, Media: &tg.InputMediaEmpty{}})
	for _, mode := range []string{"if_empty", "replace", "append"} {
		if msg := callToolErr(t, cs, "save_draft", map[string]any{"chat": 200, "text": "x", "mode": mode}); !strings.Contains(msg, "attachment") {
			t.Errorf("%s: error = %q", mode, msg)
		}
	}
	if n := len(teletest.Recorded[*tg.MessagesSaveDraftRequest](fake)); n != 0 {
		t.Errorf("%d saves, want none", n)
	}
}

func TestSaveDraftClear(t *testing.T) {
	fake, cs := draftSession(t)
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: "old", Date: 1})
	got := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "mode": "clear"})
	if got.Unchanged || got.Draft != "" || got.PreviousDraft != "old" {
		t.Errorf("clear = %+v", got)
	}
	if d := fake.Draft(aliPeer, 0); d != nil {
		t.Errorf("draft = %+v after clear", d)
	}
	if again := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "mode": "clear"}); !again.Unchanged {
		t.Errorf("clearing an empty field = %+v, want unchanged", again)
	}
}

func TestSaveDraftIntoForumTopic(t *testing.T) {
	fake, cs := draftSession(t)
	fake.AddChat(fakeForum)
	forum := &tg.PeerChannel{ChannelID: fakeForum.ID}
	fake.SetDraft(forum, 0, &tg.DraftMessage{Message: "in General", Date: 1})

	got := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": -1001889276137, "text": "for topic 5", "topic_id": 5})
	if got.PreviousDraft != "" || got.Draft != "for topic 5" {
		t.Errorf("topic draft = %+v; General's draft is not the topic's", got)
	}
	d := fake.Draft(forum, 5)
	if d == nil || d.Message != "for topic 5" {
		t.Fatalf("topic 5 draft = %+v", d)
	}
	if r, ok := d.ReplyTo.(*tg.InputReplyToMessage); !ok || r.TopMsgID != 5 || r.ReplyToMsgID != 5 {
		t.Errorf("reply_to = %#v, want top_msg_id 5", d.ReplyTo)
	}
	// The topic's own first message is not read back as a reply.
	again := callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": -1001889276137, "text": "x", "topic_id": 5, "mode": "append"})
	if a := fake.Draft(forum, 5); again.Draft != "for topic 5\nx" || a.ReplyTo.(*tg.InputReplyToMessage).ReplyToMsgID != 5 {
		t.Errorf("append in topic = %+v, reply %#v", again, a.ReplyTo)
	}
}

func TestListChatsShowsDrafts(t *testing.T) {
	fake, cs := draftSession(t)
	fake.SetDraft(aliPeer, 0, &tg.DraftMessage{Message: "unsent\nline", Date: 1})
	got := callTool[struct {
		Chats []struct {
			ID    int64  `json:"id"`
			Draft string `json:"draft"`
		} `json:"chats"`
	}](t, cs, "list_chats", nil)
	found := false
	for _, c := range got.Chats {
		if c.ID == 200 {
			found = true
			if c.Draft != "unsent line" {
				t.Errorf("Ali's draft = %q", c.Draft)
			}
		}
	}
	if !found {
		t.Fatalf("Ali missing from list_chats: %+v", got.Chats)
	}
}

func TestSaveDraftIsAudited(t *testing.T) {
	fake := teletest.New(fakeSelf)
	fake.AddUser(fakeAli)
	cs, logPath := fakeSessionAudit(t, fake, Policy{MaxDelete: 20})
	callTool[toolDraft](t, cs, "save_draft", map[string]any{"chat": 200, "text": "secret plan"})
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"tool":"save_draft"`) || strings.Contains(string(b), "secret plan") {
		t.Errorf("audit log = %s, want a save_draft line without the text", b)
	}
}

func TestSaveDraftRespectsTheAllowlist(t *testing.T) {
	fake := teletest.New(fakeSelf)
	fake.AddUser(fakeAli)
	cs := fakeSession(t, fake, Policy{MaxDelete: 20, AllowedChatIDs: []int64{100}})
	if msg := callToolErr(t, cs, "save_draft", map[string]any{"chat": 200, "text": "x"}); !strings.Contains(msg, "allowed_chat_ids") {
		t.Errorf("error = %q", msg)
	}
	if fake.Draft(aliPeer, 0) != nil {
		t.Error("draft saved outside the allowlist")
	}
}
