package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// edit delivers an edit of a message as Telegram does: the whole message
// again, with a later edit date.
func (r feedRig) edit(t *testing.T, m *tg.Message, editDate int) {
	t.Helper()
	m.SetEditDate(editDate)
	var u tg.UpdateClass = &tg.UpdateEditMessage{Message: m}
	if _, ok := m.PeerID.(*tg.PeerChannel); ok {
		u = &tg.UpdateEditChannelMessage{Message: m}
	}
	if err := r.d.Handle(context.Background(), &tg.Updates{Updates: []tg.UpdateClass{u}, Users: users,
		Chats: []tg.ChatClass{&tg.Channel{ID: groupPlain, Title: "Pos", Megagroup: true}}}); err != nil {
		t.Fatal(err)
	}
}

// editedMessage is a feed message with what an edit adds.
type editedMessage struct {
	Seq          int64   `json:"seq"`
	ID           int     `json:"id"`
	Text         string  `json:"text"`
	Edited       bool    `json:"edited"`
	PreviousText *string `json:"previous_text"`
	MentionsMe   *bool   `json:"mentions_me"`
	AddressedTo  []struct {
		ID int64 `json:"id"`
	} `json:"addressed_to"`
}

// readEdits returns every buffered message by id, through get_new_messages.
func (r feedRig) readEdits(t *testing.T) map[int]editedMessage {
	t.Helper()
	res, err := r.cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_new_messages",
		Arguments: map[string]any{"limit": 100}})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError {
		t.Fatalf("get_new_messages: %s", text)
	}
	var b struct {
		Messages []editedMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(text), &b); err != nil {
		t.Fatalf("%v in %s", err, text)
	}
	out := map[int]editedMessage{}
	for _, m := range b.Messages {
		out[m.ID] = m
	}
	return out
}

func previous(m editedMessage) string {
	if m.PreviousText == nil {
		return "<missing>"
	}
	return *m.PreviousText
}

func TestFeedEditCarriesPreviousText(t *testing.T) {
	r := newFeedRig(t)
	r.push(t, inGroup(50, alice, "deploy at 5"))
	r.edit(t, inGroup(50, alice, "deploy at 6"), 1000)
	got := r.readEdits(t)[50]
	if got.Text != "deploy at 6" || !got.Edited || previous(got) != "deploy at 5" {
		t.Errorf("edit: text=%q edited=%v previous_text=%q", got.Text, got.Edited, previous(got))
	}
}

func TestFeedPreviousTextIsCut(t *testing.T) {
	r := newFeedRig(t)
	r.push(t, inGroup(51, alice, strings.Repeat("я", 600)))
	r.edit(t, inGroup(51, alice, "short now"), 1000)
	if p := previous(r.readEdits(t)[51]); p != strings.Repeat("я", 500) {
		t.Errorf("previous_text has %d characters, want the first 500", len([]rune(p)))
	}
}

func TestFeedSecondEditCarriesTheFirstEdit(t *testing.T) {
	r := newFeedRig(t)
	r.push(t, inGroup(52, alice, "v1"))
	r.edit(t, inGroup(52, alice, "v2"), 1000)
	r.edit(t, inGroup(52, alice, "v3"), 2000)
	if got := r.readEdits(t)[52]; got.Text != "v3" || previous(got) != "v2" {
		t.Errorf("second edit: text=%q previous_text=%q, want v3 after v2", got.Text, previous(got))
	}
}

func TestFeedEditOfUnbufferedMessageHasNoPreviousText(t *testing.T) {
	r := newFeedRig(t)
	r.edit(t, inGroup(53, alice, "edited before I watched"), 1000)
	got, ok := r.readEdits(t)[53]
	if !ok || !got.Edited || got.PreviousText != nil {
		t.Errorf("edit of an unbuffered message: delivered=%v %+v previous_text=%q", ok, got, previous(got))
	}
}

func TestFeedNewMessageHasNoPreviousText(t *testing.T) {
	r := newFeedRig(t)
	r.push(t, inGroup(54, alice, "hello"))
	if got := r.readEdits(t)[54]; got.PreviousText != nil {
		t.Errorf("new message carries previous_text %q", previous(got))
	}
}

func TestFeedRedeliveredEditChangesNothing(t *testing.T) {
	r := newFeedRig(t)
	r.push(t, inGroup(55, alice, "v1"))
	r.edit(t, inGroup(55, alice, "v2"), 1000)
	before := r.readEdits(t)[55]
	r.edit(t, inGroup(55, alice, "v2"), 1000)
	after := r.readEdits(t)[55]
	if after.Seq != before.Seq || previous(after) != "v1" {
		t.Errorf("redelivered edit: seq %d -> %d, previous_text=%q (want v1)", before.Seq, after.Seq, previous(after))
	}
}

// The buffer holds sanitised text, so a raw row stands for one written by
// a version that sanitised less.
func TestFeedPreviousTextIsSanitised(t *testing.T) {
	r := newFeedRig(t, `CREATE TABLE feed_messages (
		account TEXT NOT NULL, chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, peer_kind TEXT NOT NULL,
		topic_id INTEGER NOT NULL DEFAULT 0, date_unix INTEGER NOT NULL, edit_date INTEGER NOT NULL DEFAULT 0,
		seq INTEGER NOT NULL, body TEXT NOT NULL, out INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (account, chat_id, message_id));
		CREATE TABLE feed_counter (account TEXT PRIMARY KEY, seq INTEGER NOT NULL DEFAULT 0,
			pruned_through INTEGER NOT NULL DEFAULT 0);
		INSERT INTO feed_counter VALUES ('default', 1, 0);
		INSERT INTO feed_messages VALUES ('default', -1001889276137, 56, 'channel', 0, 0, 0, 1,
			'{"id":56,"chat_id":-1001889276137,"from_id":42,"text":"hidden⁦ text\u0007"}', 0)`)
	r.edit(t, inGroup(56, alice, "clean"), 1000)
	if p := previous(r.readEdits(t)[56]); p != "hidden text" {
		t.Errorf("previous_text = %q, want it sanitised", p)
	}
}

func TestFeedEditRecomputesWhoItIsFor(t *testing.T) {
	r := newFeedRig(t)
	r.push(t, inGroup(57, alice, "anyone around?"))
	m := inGroup(57, alice, "@kamol_dev around?")
	m.Entities = []tg.MessageEntityClass{&tg.MessageEntityMention{Offset: 0, Length: 10}}
	r.edit(t, m, 1000)
	got := r.readEdits(t)[57]
	if flag(got.MentionsMe) != "true" || len(got.AddressedTo) != 1 || got.AddressedTo[0].ID != selfID {
		t.Errorf("edit naming me: mentions_me=%s addressed_to=%+v", flag(got.MentionsMe), got.AddressedTo)
	}
}

func TestFeedDescriptionNamesPreviousText(t *testing.T) {
	if d := toolNames(t, newFeedRig(t).cs)["get_new_messages"].Description; !strings.Contains(d, "previous_text") {
		t.Error("get_new_messages description does not name previous_text")
	}
}
