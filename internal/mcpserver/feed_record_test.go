package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/feed"
	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
	"github.com/itskamol/telegram-mcp-go/internal/tele/teletest"
)

// These tests feed raw Telegram updates to the feed's update handler and
// read the result as an agent does, through get_new_messages.

const (
	selfID      = 1
	selfName    = "Kamol_Dev" // the account's username, in another case than mentions use
	groupPlain  = 1889276137
	groupMarked = -1001889276137
	alice       = 42 // another member of the group
	bob         = 43
)

type feedRig struct {
	cs *mcp.ClientSession
	d  tg.UpdateDispatcher
	h  *feed.Handler
	tg *teletest.Telegram // answers the handler's own requests, such as a reply target
}

// newFeedRig builds a server with a feed; before, if given, prepares the
// database first, as an older version would have left it.
func newFeedRig(t *testing.T, before ...string) feedRig {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range before {
		if _, err := db.SQL.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	store, err := feed.NewStore(context.Background(), db, "default")
	if err != nil {
		t.Fatal(err)
	}
	scope := feed.Scope{Chats: feed.Watch{groupMarked: nil, alice: nil}}
	h := feed.NewHandler(store, scope, slog.New(slog.NewTextHandler(io.Discard, nil)))
	fake := teletest.New(users[0].(*tg.User))
	fake.AddUser(users[1].(*tg.User))
	fake.AddUser(users[2].(*tg.User))
	fake.AddChat(&tg.Channel{ID: groupPlain, Title: "Pos", Megagroup: true})
	h.Service = &tele.Service{API: tg.NewClient(fake), Peers: storage.NewPeers(db, "default"), SelfID: selfID,
		Me: tele.Me{Name: "Kamol", Username: selfName}}
	h.Backoff = time.Millisecond
	d := tg.NewUpdateDispatcher()
	h.Register(d)
	cs := connectFeed(t, Policy{MaxDelete: 20}, &Feed{Store: store, Consumers: feed.NewConsumers(store, scope, feed.SystemClock)})
	return feedRig{cs: cs, d: d, h: h, tg: fake}
}

var users = []tg.UserClass{
	&tg.User{ID: selfID, FirstName: "Kamol", Username: selfName},
	&tg.User{ID: alice, FirstName: "Alice", Username: "alice"},
	&tg.User{ID: bob, FirstName: "Bob", Username: "bob"},
}

// push delivers one new message as Telegram does, with the users it names.
func (r feedRig) push(t *testing.T, m *tg.Message) {
	t.Helper()
	if m.Date == 0 {
		m.Date = int(time.Now().Unix())
	}
	var u tg.UpdateClass = &tg.UpdateNewMessage{Message: m}
	if _, ok := m.PeerID.(*tg.PeerChannel); ok {
		u = &tg.UpdateNewChannelMessage{Message: m}
	}
	if err := r.d.Handle(context.Background(), &tg.Updates{Updates: []tg.UpdateClass{u}, Users: users,
		Chats: []tg.ChatClass{&tg.Channel{ID: groupPlain, Title: "Pos", Megagroup: true}}}); err != nil {
		t.Fatal(err)
	}
}

// wireMessage is a feed message as the agent reads it.
type wireMessage struct {
	ID          int    `json:"id"`
	FromID      int64  `json:"from_id"`
	Text        string `json:"text"`
	ReplyTo     int    `json:"reply_to"`
	TopicID     int    `json:"topic_id"`
	MentionsMe  *bool  `json:"mentions_me"`
	ReplyToMe   *bool  `json:"reply_to_me"`
	AddressedTo []struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"addressed_to"`
	Reply *struct {
		ID       int    `json:"id"`
		FromID   int64  `json:"from_id"`
		FromName string `json:"from_name"`
		Text     string `json:"text"`
		Media    string `json:"media"`
	} `json:"reply"`
}

// read returns every buffered message by id, through get_new_messages.
func (r feedRig) read(t *testing.T) map[int]wireMessage {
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
		Messages []wireMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(text), &b); err != nil {
		t.Fatalf("%v in %s", err, text)
	}
	out := map[int]wireMessage{}
	for _, m := range b.Messages {
		out[m.ID] = m
	}
	return out
}

func inGroup(id int, from int64, text string) *tg.Message {
	m := &tg.Message{ID: id, PeerID: &tg.PeerChannel{ChannelID: groupPlain}, Message: text}
	m.SetFromID(&tg.PeerUser{UserID: from})
	return m
}

func flag(b *bool) string {
	switch {
	case b == nil:
		return "missing"
	case *b:
		return "true"
	}
	return "false"
}

func addressed(m wireMessage) map[int64]string {
	out := map[int64]string{}
	for _, a := range m.AddressedTo {
		out[a.ID] = a.Username
	}
	return out
}

func TestFeedSaysWhetherItMentionsMe(t *testing.T) {
	r := newFeedRig(t)
	byName := inGroup(1, alice, "@kamol_dev can you look")
	byName.Entities = []tg.MessageEntityClass{&tg.MessageEntityMention{Offset: 0, Length: 10}}
	byLink := inGroup(2, alice, "Kamol, look")
	byLink.Entities = []tg.MessageEntityClass{&tg.MessageEntityMentionName{Offset: 0, Length: 5, UserID: selfID}}
	marked := inGroup(3, alice, "flagged by Telegram")
	marked.Mentioned = true
	other := inGroup(4, alice, "@bob can you look")
	other.Entities = []tg.MessageEntityClass{&tg.MessageEntityMention{Offset: 0, Length: 4}}
	for _, m := range []*tg.Message{byName, byLink, marked, other} {
		r.push(t, m)
	}

	got := r.read(t)
	for _, id := range []int{1, 2, 3} {
		if flag(got[id].MentionsMe) != "true" {
			t.Errorf("message %d: mentions_me = %s, want true", id, flag(got[id].MentionsMe))
		}
	}
	if flag(got[4].MentionsMe) != "false" {
		t.Errorf("mention of bob only: mentions_me = %s, want false", flag(got[4].MentionsMe))
	}
	if to := addressed(got[4]); len(to) != 1 || to[bob] != "bob" {
		t.Errorf("mention of bob only: addressed_to = %+v, want bob", got[4].AddressedTo)
	}
	if to := addressed(got[1]); to[selfID] != "kamol_dev" && to[selfID] != selfName {
		t.Errorf("mention of me: addressed_to = %+v, want me", got[1].AddressedTo)
	}
}

func TestFeedDescriptionNamesTheAddressFields(t *testing.T) {
	d := toolNames(t, newFeedRig(t).cs)["get_new_messages"].Description
	for _, f := range []string{"mentions_me", "reply_to_me", "addressed_to", "reply"} {
		if !strings.Contains(d, f) {
			t.Errorf("get_new_messages description does not name %s", f)
		}
	}
}

func replyTo(m *tg.Message, target int) *tg.Message {
	m.ReplyTo = &tg.MessageReplyHeader{ReplyToMsgID: target}
	return m
}

func TestFeedRepliesCarryTheirTarget(t *testing.T) {
	r := newFeedRig(t)
	mine := inGroup(10, selfID, "deploy is done")
	mine.Out = true
	r.push(t, mine)
	r.push(t, inGroup(11, bob, strings.Repeat("я", 250)))
	r.push(t, replyTo(inGroup(12, alice, "thanks!"), 10))
	r.push(t, replyTo(inGroup(13, alice, "agreed"), 11))
	photo := replyTo(inGroup(14, alice, ""), 11)
	photo.Media = &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 1}}
	r.push(t, photo)
	doc := replyTo(inGroup(15, alice, "log"), 10)
	doc.Media = &tg.MessageMediaDocument{Document: &tg.Document{ID: 2, MimeType: "text/plain"}}
	r.push(t, doc)
	r.push(t, replyTo(inGroup(16, alice, "what about that?"), 5)) // 5 was never buffered
	got := r.read(t)

	if m := got[12]; flag(m.ReplyToMe) != "true" || m.Reply == nil || m.Reply.ID != 10 || m.Reply.Text != "deploy is done" {
		t.Errorf("reply to my message: reply_to_me=%s reply=%+v", flag(m.ReplyToMe), m.Reply)
	}
	if to := addressed(got[12]); len(to) != 1 || to[selfID] != selfName {
		t.Errorf("reply to my message: addressed_to = %+v, want me", got[12].AddressedTo)
	}
	wantText := strings.Repeat("я", 200)
	for _, id := range []int{13, 14} {
		m := got[id]
		if flag(m.ReplyToMe) != "false" || m.Reply == nil {
			t.Errorf("reply %d to bob: reply_to_me=%s reply=%+v", id, flag(m.ReplyToMe), m.Reply)
			continue
		}
		if m.Reply.FromID != bob || m.Reply.FromName != "Bob" || m.Reply.Text != wantText {
			t.Errorf("reply %d to bob: reply = %+v", id, *m.Reply)
		}
		if to := addressed(m); to[bob] != "bob" {
			t.Errorf("reply %d to bob: addressed_to = %+v", id, m.AddressedTo)
		}
	}
	if m := got[15]; flag(m.ReplyToMe) != "true" || m.Reply == nil || m.Reply.ID != 10 {
		t.Errorf("document replying to me: reply_to_me=%s reply=%+v", flag(m.ReplyToMe), m.Reply)
	}
	m, ok := got[16]
	if !ok {
		t.Fatal("a reply to a message not in the buffer was not delivered")
	}
	if m.Reply == nil || m.Reply.ID != 5 || m.Reply.FromID != 0 || m.Reply.Text != "" || flag(m.ReplyToMe) != "false" {
		t.Errorf("reply to an unbuffered message: reply_to_me=%s reply=%+v", flag(m.ReplyToMe), m.Reply)
	}
}

func TestFeedPrivateChatIsAddressedToMe(t *testing.T) {
	r := newFeedRig(t)
	in := &tg.Message{ID: 20, PeerID: &tg.PeerUser{UserID: alice}, Message: "hi"}
	in.SetFromID(&tg.PeerUser{UserID: alice})
	out := &tg.Message{ID: 21, PeerID: &tg.PeerUser{UserID: alice}, Message: "hello", Out: true}
	r.push(t, in)
	r.push(t, out)
	got := r.read(t)
	if to := addressed(got[20]); to[selfID] != selfName {
		t.Errorf("incoming private message: addressed_to = %+v, want me", got[20].AddressedTo)
	}
	if to := addressed(got[21]); len(to) != 0 {
		t.Errorf("my own private message: addressed_to = %+v, want none", got[21].AddressedTo)
	}
}

func TestFeedTopicIsNotAReply(t *testing.T) {
	r := newFeedRig(t)
	r.push(t, inGroup(33, bob, "topic start"))
	inTopic := inGroup(34, alice, "in the topic")
	inTopic.ReplyTo = &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 33}
	r.push(t, inTopic)
	replyInTopic := inGroup(35, alice, "reply in the topic")
	replyInTopic.ReplyTo = &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 34, ReplyToTopID: 33}
	r.push(t, replyInTopic)
	got := r.read(t)
	if m := got[34]; m.TopicID != 33 || m.Reply != nil || len(m.AddressedTo) != 0 {
		t.Errorf("message in a topic: topic=%d reply=%+v addressed_to=%+v", m.TopicID, m.Reply, m.AddressedTo)
	}
	if m := got[35]; m.TopicID != 33 || m.Reply == nil || m.Reply.ID != 34 || m.Reply.FromID != alice {
		t.Errorf("reply in a topic: topic=%d reply=%+v", m.TopicID, m.Reply)
	}
}

// A database of the previous version gains the new columns, and its rows
// are delivered with the new flags false.
func TestFeedOpensThePreviousSchema(t *testing.T) {
	r := newFeedRig(t, `CREATE TABLE feed_messages (
		account TEXT NOT NULL, chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, peer_kind TEXT NOT NULL,
		topic_id INTEGER NOT NULL DEFAULT 0, date_unix INTEGER NOT NULL, edit_date INTEGER NOT NULL DEFAULT 0,
		seq INTEGER NOT NULL, body TEXT NOT NULL, out INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (account, chat_id, message_id));
		CREATE TABLE feed_counter (account TEXT PRIMARY KEY, seq INTEGER NOT NULL DEFAULT 0,
			pruned_through INTEGER NOT NULL DEFAULT 0);
		INSERT INTO feed_counter VALUES ('default', 1, 0);
		INSERT INTO feed_messages VALUES ('default', -1001889276137, 7, 'channel', 0, 0, 0, 1,
			'{"id":7,"chat_id":-1001889276137,"from_id":42,"text":"@kamol_dev old"}', 0)`)
	r.push(t, replyTo(inGroup(8, bob, "new"), 7))
	got := r.read(t)
	old, ok := got[7]
	if !ok || old.Text != "@kamol_dev old" || flag(old.MentionsMe) != "false" || flag(old.ReplyToMe) != "false" {
		t.Fatalf("old row: %+v (delivered %v)", old, ok)
	}
	if m := got[8]; m.Reply == nil || m.Reply.FromID != alice || m.Reply.Text != "@kamol_dev old" {
		t.Errorf("reply to an old row: %+v", m.Reply)
	}
}

func TestFeedSanitisesNewFields(t *testing.T) {
	r := newFeedRig(t)
	users = append(users, &tg.User{ID: 44, FirstName: "Eve‮", Username: "eve​x"})
	t.Cleanup(func() { users = users[:len(users)-1] })
	r.push(t, inGroup(40, 44, "hidden⁦ text\u0007"))
	m := replyTo(inGroup(41, alice, "@eve​x look"), 40)
	m.Entities = []tg.MessageEntityClass{&tg.MessageEntityMention{Offset: 0, Length: 6}}
	r.push(t, m)
	got := r.read(t)[41]
	if got.Reply == nil || got.Reply.Text != "hidden text" || got.Reply.FromName != "Eve" {
		t.Errorf("reply not sanitised: %+v", got.Reply)
	}
	if len(got.AddressedTo) == 0 {
		t.Error("addressed_to empty")
	}
	for _, a := range got.AddressedTo {
		if a.Username != "evex" {
			t.Errorf("addressed_to not sanitised: %+v", got.AddressedTo)
		}
	}
}
