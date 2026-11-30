package feed

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
)

// fakeClock is time the test moves by hand. Every After is reported on
// arms, so the test knows when the wait has armed a timer, and Advance
// says which timers it fired.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Duration
	timers []*fakeTimer
	arms   chan arm
}

type fakeTimer struct {
	at    time.Duration
	ch    chan time.Time
	fired bool
}

// arm is one After call: the timer's id (in arming order) and duration.
type arm struct {
	id int
	d  time.Duration
}

func newFakeClock() *fakeClock { return &fakeClock{arms: make(chan arm, 64)} }

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	t := &fakeTimer{at: c.now + d, ch: make(chan time.Time, 1)}
	c.timers = append(c.timers, t)
	id := len(c.timers) - 1
	c.mu.Unlock()
	c.arms <- arm{id: id, d: d}
	return t.ch
}

// Advance moves time on by d and fires every timer now due; it returns
// their ids.
func (c *fakeClock) Advance(d time.Duration) []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now += d
	var fired []int
	for id, t := range c.timers {
		if !t.fired && t.at <= c.now {
			t.fired = true
			t.ch <- time.Time{}
			fired = append(fired, id)
		}
	}
	return fired
}

type nextResult struct {
	b   Batch
	err error
}

// settleFixture is a consumer that wakes only for mentions, so a test can
// send both waking and quiet messages to chat -1001.
type settleFixture struct {
	t     *testing.T
	c     *Consumers
	clock *fakeClock
	done  chan nextResult
	id    int
}

func newSettleFixture(t *testing.T) *settleFixture {
	t.Helper()
	clock := newFakeClock()
	c := NewConsumers(newStore(t), Scope{}, clock)
	if _, _, err := c.SetFilter(context.Background(), "c", FilterChange{Wake: WakeAddressed}); err != nil {
		t.Fatal(err)
	}
	return &settleFixture{t: t, c: c, clock: clock, done: make(chan nextResult, 1)}
}

// put stores the next message of chat -1001; waking ones mention the
// account.
func (f *settleFixture) put(waking bool) {
	f.t.Helper()
	f.id++
	r := Record{Message: tele.Message{ChatID: -1001, ID: f.id, FromID: 11}, MentionsMe: waking}
	if _, err := f.c.store.UpsertRecord(context.Background(), storage.KindChannel, 0, r, int(time.Now().Unix())); err != nil {
		f.t.Fatal(err)
	}
}

func (f *settleFixture) start(r Request) {
	go func() {
		b, err := f.c.Next(context.Background(), "c", r)
		f.done <- nextResult{b, err}
	}()
}

// nextArm waits for the call to arm a timer; the call returning instead
// fails the test.
func (f *settleFixture) nextArm() arm {
	f.t.Helper()
	select {
	case a := <-f.clock.arms:
		return a
	case r := <-f.done:
		f.t.Fatalf("call returned early with %d messages, err %v", len(r.b.Items), r.err)
	case <-time.After(10 * time.Second):
		f.t.Fatal("no timer armed")
	}
	return arm{}
}

func (f *settleFixture) result() Batch {
	f.t.Helper()
	select {
	case r := <-f.done:
		if r.err != nil {
			f.t.Fatal(r.err)
		}
		return r.b
	case <-time.After(10 * time.Second):
		f.t.Fatal("call did not return")
	}
	return Batch{}
}

func wakesOf(b Batch) []bool {
	w := make([]bool, len(b.Items))
	for i, it := range b.Items {
		w[i] = it.Wakes
	}
	return w
}

// A burst of five, a mention then four quiet follow-ups a second apart,
// comes back as one batch once the chat has been quiet for the settle.
// Each quiet message restarts the settle and is in the batch.
func TestSettleCollectsABurstUntilTheChatIsQuiet(t *testing.T) {
	f := newSettleFixture(t)
	f.start(Request{Wait: 30 * time.Second, Settle: 2 * time.Second})
	if a := f.nextArm(); a.d != 30*time.Second {
		t.Fatalf("first timer %v, want the 30s wait", a.d)
	}
	f.put(true)
	live := f.nextArm()
	if live.d != 2*time.Second {
		t.Fatalf("settle armed for %v, want 2s", live.d)
	}
	for range 4 {
		if fired := f.clock.Advance(time.Second); slices.Contains(fired, live.id) {
			t.Fatal("settle ended while the burst went on")
		}
		f.put(false)
		live = f.nextArm()
		if live.d != 2*time.Second {
			t.Fatalf("quiet message re-armed the settle for %v, want 2s", live.d)
		}
	}
	if fired := f.clock.Advance(2*time.Second - time.Millisecond); slices.Contains(fired, live.id) {
		t.Fatal("settle ended before the chat was quiet for 2s")
	}
	if fired := f.clock.Advance(time.Millisecond); !slices.Contains(fired, live.id) {
		t.Fatal("settle did not end after 2s of quiet")
	}
	b := f.result()
	if want := []bool{true, false, false, false, false}; !slices.Equal(wakesOf(b), want) {
		t.Fatalf("wakes %v, want %v", wakesOf(b), want)
	}
	if b.Cursor != b.Items[4].Seq {
		t.Fatalf("cursor %d, want the last message's seq %d", b.Cursor, b.Items[4].Seq)
	}
}

// A chat that never goes quiet cannot hold the batch back: the call
// returns at the end of the wait with what has arrived.
func TestSettleEndsAtTheWait(t *testing.T) {
	f := newSettleFixture(t)
	f.start(Request{Wait: 5 * time.Second, Settle: 2 * time.Second})
	wait := f.nextArm()
	f.put(true)
	f.nextArm()
	for range 4 {
		f.clock.Advance(time.Second)
		f.put(false)
		f.nextArm()
	}
	if fired := f.clock.Advance(time.Second); !slices.Contains(fired, wait.id) {
		t.Fatal("the wait did not end at 5s")
	}
	if b := f.result(); len(b.Items) != 5 {
		t.Fatalf("got %d messages, want the 5 that arrived", len(b.Items))
	}
}

// A waking message pending when the call starts begins the settle at
// once. A settle longer than the wait is cut to the wait.
func TestSettleStartsAtOnceForAPendingMessage(t *testing.T) {
	f := newSettleFixture(t)
	f.put(false)
	f.put(true)
	f.start(Request{Wait: 5 * time.Second, Settle: 60 * time.Second})
	f.nextArm() // the wait
	if a := f.nextArm(); a.d != 5*time.Second {
		t.Fatalf("settle armed for %v, want it capped at the 5s wait", a.d)
	}
	f.clock.Advance(5 * time.Second)
	if want := []bool{false, true}; !slices.Equal(wakesOf(f.result()), want) {
		t.Fatal("batch should hold the quiet message and the mention")
	}

	f = newSettleFixture(t)
	f.put(true)
	f.start(Request{Wait: 30 * time.Second, Settle: 2 * time.Second})
	f.nextArm()
	settle := f.nextArm()
	if fired := f.clock.Advance(2 * time.Second); !slices.Contains(fired, settle.id) {
		t.Fatal("settle did not end after 2s")
	}
	if b := f.result(); len(b.Items) != 1 {
		t.Fatalf("got %d messages, want 1", len(b.Items))
	}
}

// Quiet messages alone never start the settle: the call ends at the wait
// with pending, as without a settle.
func TestSettleWithoutAWakingMessageEndsWithPending(t *testing.T) {
	f := newSettleFixture(t)
	f.put(false)
	f.start(Request{Wait: 30 * time.Second, Settle: 2 * time.Second})
	f.nextArm()
	f.put(false)
	f.clock.Advance(30 * time.Second)
	b := f.result()
	if len(b.Items) != 0 || b.Pending != 2 || b.Cursor != 0 {
		t.Fatalf("got %d messages, pending %d, cursor %d; want none, 2, 0", len(b.Items), b.Pending, b.Cursor)
	}
}

// A settle needs a wait to settle within; alone it is refused.
func TestSettleWithoutAWaitIsRefused(t *testing.T) {
	f := newSettleFixture(t)
	f.put(true)
	_, err := f.c.Next(context.Background(), "c", Request{Settle: 2 * time.Second})
	if err == nil || !strings.Contains(err.Error(), "wait") {
		t.Fatalf("err = %v, want a refusal naming the wait", err)
	}
}

// A settle refuses an ack ahead of what was delivered, as a plain read does.
func TestSettleRefusesAnAckAhead(t *testing.T) {
	f := newSettleFixture(t)
	_, err := f.c.Next(context.Background(), "c", Request{Ack: 99, Wait: 10 * time.Second, Settle: time.Second})
	if !errors.Is(err, ErrAckAhead) {
		t.Fatalf("err %v, want ErrAckAhead", err)
	}
}

// A loss ends a settle at once, under any wake filter: the agent must hear
// of it.
func TestSettleEndsAtOnceForALoss(t *testing.T) {
	s := newStore(t)
	c := NewConsumers(s, Scope{}, newFakeClock()) // never advanced
	if _, _, err := s.SetFilter(context.Background(), "c", FilterChange{Wake: WakeAddressed}); err != nil {
		t.Fatal(err)
	}
	putOld(t, s, msg(group, 1, 0, "quiet, unread"))
	prune(t, s)
	b, err := c.Next(context.Background(), "c", Request{Wait: 10 * time.Second, Settle: time.Second})
	if err != nil || !b.Gap || b.Lost != 1 || len(b.Items) != 0 {
		t.Fatalf("settle with a loss pending: %+v %v", b, err)
	}
}
