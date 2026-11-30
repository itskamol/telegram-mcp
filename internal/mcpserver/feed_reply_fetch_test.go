package mcpserver

import (
	"strings"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/itskamol/telegram-mcp-go/internal/tele/teletest"
)

// These tests reply to messages the buffer never saw; the scripted
// Telegram answers, fails or stalls the one fetch of the target.

func fetches(r feedRig) int {
	return len(teletest.Recorded[*tg.ChannelsGetMessagesRequest](r.tg))
}

func TestFeedReplyToUnbufferedMessageIsFetched(t *testing.T) {
	r := newFeedRig(t)
	r.tg.AddMessage(inGroup(5, bob, strings.Repeat("я", 250)))
	mine := inGroup(6, selfID, "deploy is done")
	mine.Out = true
	r.tg.AddMessage(mine)

	r.push(t, replyTo(inGroup(20, alice, "re"), 5))
	r.push(t, replyTo(inGroup(21, alice, "re"), 6))
	got := r.read(t)

	m := got[20]
	if m.Reply == nil || m.Reply.ID != 5 || m.Reply.FromID != bob || m.Reply.FromName != "Bob" ||
		m.Reply.Text != strings.Repeat("я", 200) {
		t.Fatalf("reply to bob's unbuffered message: reply = %+v", m.Reply)
	}
	if flag(m.ReplyToMe) != "false" || addressed(m)[bob] != "bob" {
		t.Errorf("reply to bob: reply_to_me=%s addressed_to=%+v", flag(m.ReplyToMe), m.AddressedTo)
	}
	m = got[21]
	if m.Reply == nil || m.Reply.ID != 6 || m.Reply.Text != "deploy is done" || flag(m.ReplyToMe) != "true" {
		t.Fatalf("reply to my unbuffered message: reply_to_me=%s reply=%+v", flag(m.ReplyToMe), m.Reply)
	}
	if to := addressed(m); len(to) != 1 || to[selfID] != selfName {
		t.Errorf("reply to me: addressed_to = %+v, want me", m.AddressedTo)
	}
}
