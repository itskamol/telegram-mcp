package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/feed"
	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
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
}

func newFeedRig(t *testing.T) feedRig {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := feed.NewStore(context.Background(), db, "default")
	if err != nil {
		t.Fatal(err)
	}
	scope := feed.Scope{Chats: feed.Watch{groupMarked: nil, alice: nil}}
	h := feed.NewHandler(store, feed.NewNotifier(), scope, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.Service = &tele.Service{Peers: storage.NewPeers(db, "default"), SelfID: selfID,
		Me: tele.Me{Name: "Kamol", Username: selfName}}
	h.Backoff = time.Millisecond
	d := tg.NewUpdateDispatcher()
	h.Register(d)
	cs := connectFeed(t, Policy{MaxDelete: 20}, &Feed{Store: store, Notify: h.Notify, Scope: scope})
	return feedRig{cs: cs, d: d}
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
