package mcpserver

import (
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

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

func TestFeedRepliesToOneUnbufferedTargetFetchItOnce(t *testing.T) {
	r := newFeedRig(t)
	r.tg.AddMessage(inGroup(5, bob, "who broke main?"))
	r.push(t, replyTo(inGroup(20, alice, "not me"), 5))
	r.push(t, replyTo(inGroup(21, selfID, "nor me"), 5))
	got := r.read(t)
	for _, id := range []int{20, 21} {
		if m := got[id]; m.Reply == nil || m.Reply.Text != "who broke main?" {
			t.Errorf("reply %d: reply = %+v", id, m.Reply)
		}
	}
	if n := fetches(r); n != 1 {
		t.Fatalf("two replies to one target made %d fetches, want 1", n)
	}
}

// pushTimed delivers m and fails if the update takes longer than limit.
func pushTimed(t *testing.T, r feedRig, m *tg.Message, limit time.Duration) {
	t.Helper()
	start := time.Now()
	r.push(t, m)
	if d := time.Since(start); d > limit {
		t.Fatalf("update %d took %v, want under %v", m.ID, d, limit)
	}
}

// onlyID checks message id was delivered with a reply naming only target.
func onlyID(t *testing.T, got map[int]wireMessage, id, target int) {
	t.Helper()
	m, ok := got[id]
	if !ok {
		t.Fatalf("message %d was not delivered", id)
	}
	if m.Reply == nil || m.Reply.ID != target || m.Reply.FromID != 0 || m.Reply.FromName != "" || m.Reply.Text != "" ||
		flag(m.ReplyToMe) != "false" {
		t.Errorf("message %d: reply_to_me=%s reply=%+v, want only id %d", id, flag(m.ReplyToMe), m.Reply, target)
	}
}

func TestFeedFailedReplyFetchLeavesOnlyTheID(t *testing.T) {
	r := newFeedRig(t)
	r.tg.AddMessage(inGroup(5, bob, "secret"))
	r.tg.Fail(tg.ChannelsGetMessagesRequestTypeID, tgerr.New(400, "CHANNEL_PRIVATE"))
	r.push(t, replyTo(inGroup(20, alice, "re"), 5))
	r.push(t, replyTo(inGroup(21, alice, "re again"), 5))
	got := r.read(t)
	onlyID(t, got, 20, 5)
	onlyID(t, got, 21, 5)
	if n := fetches(r); n != 1 {
		t.Fatalf("a failed fetch was made %d times, want 1 and no retry", n)
	}
}

func TestFeedReplyToDeletedTargetLeavesOnlyTheID(t *testing.T) {
	r := newFeedRig(t) // message 5 was never scripted: Telegram answers messageEmpty
	r.push(t, replyTo(inGroup(20, alice, "re"), 5))
	onlyID(t, r.read(t), 20, 5)
}

func TestFeedFloodWaitOnReplyFetchIsNotWaitedOut(t *testing.T) {
	r := newFeedRig(t)
	r.tg.AddMessage(inGroup(5, bob, "a"))
	r.tg.AddMessage(inGroup(6, bob, "b"))
	r.tg.Fail(tg.ChannelsGetMessagesRequestTypeID, tgerr.New(420, "FLOOD_WAIT_30"))
	pushTimed(t, r, replyTo(inGroup(20, alice, "re"), 5), time.Second)
	r.tg.Fail(tg.ChannelsGetMessagesRequestTypeID, nil)
	pushTimed(t, r, replyTo(inGroup(21, alice, "re"), 6), time.Second)
	got := r.read(t)
	onlyID(t, got, 20, 5)
	onlyID(t, got, 21, 6) // still inside the flood wait: Telegram is not asked
	if n := fetches(r); n != 1 {
		t.Fatalf("%d fetches during a flood wait, want 1", n)
	}
}

func TestFeedStalledReplyFetchTimesOut(t *testing.T) {
	r := newFeedRig(t)
	r.h.ReplyTimeout = 100 * time.Millisecond
	r.tg.AddMessage(inGroup(5, bob, "a"))
	r.tg.AddMessage(inGroup(6, bob, "b"))
	r.tg.Stall(tg.ChannelsGetMessagesRequestTypeID, true)
	pushTimed(t, r, replyTo(inGroup(20, alice, "re"), 5), time.Second)
	pushTimed(t, r, replyTo(inGroup(21, alice, "re"), 6), time.Second)
	got := r.read(t)
	onlyID(t, got, 20, 5)
	onlyID(t, got, 21, 6)
	if n := fetches(r); n != 1 {
		t.Fatalf("%d fetches after a timeout, want 1: the next reply must not wait again", n)
	}
}
