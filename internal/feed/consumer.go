package feed

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// MaxWait caps a wait. It stays below the MCP tool time limit, so a long
// poll ends with an answer.
const MaxWait = 45 * time.Second

// Batch limits: the default and the most one answer holds.
const (
	DefaultLimit = 50
	MaxLimit     = 100
)

// Clock is where a wait gets its time, so tests can end one without
// sleeping.
type Clock interface {
	// After returns a channel that receives once d has passed.
	After(d time.Duration) <-chan time.Time
}

// SystemClock is real time.
var SystemClock Clock = systemClock{}

type systemClock struct{}

func (systemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Consumers owns everything about a consumer: its cursor and ack rule,
// its read filter, the watch_all rule and waiting for messages.
type Consumers struct {
	store *Store
	scope Scope
	clock Clock
}

// NewConsumers serves the consumers of store within scope, waiting on
// clock.
func NewConsumers(store *Store, scope Scope, clock Clock) *Consumers {
	return &Consumers{store: store, scope: scope, clock: clock}
}

// Scope is what the server buffers.
func (c *Consumers) Scope() Scope { return c.scope }

// Request is one Next call.
type Request struct {
	// Ack is the cursor of the previous batch, once handled: it
	// acknowledges every message up to it. Zero acknowledges nothing new.
	Ack int64
	// Limit is the most messages to return; 0 means DefaultLimit, and
	// more than MaxLimit means MaxLimit.
	Limit int
	// Wait is how long to wait for a message when none is pending,
	// capped at MaxWait; 0 answers at once.
	Wait time.Duration
	// Settle, with a Wait, keeps a wait collecting after the first waking
	// message until the consumer's read filter has let no new message
	// through for this long; capped at Wait. Without a Wait it is refused.
	Settle time.Duration
}

// Next acknowledges up to r.Ack, then returns the consumer's next batch,
// waiting as r asks. Without a wait the batch holds whatever is pending.
// A wait ends once a message the wake filter lets through is pending, or a
// loss (Batch.Gap); the batch then holds every pending message in order,
// quiet ones included. A wait that ends without either returns no
// messages, the count of quiet ones as Pending, and the cursor where it
// was. A cancelled wait returns the context's error.
//
// With r.Settle the wait does not end at the first waking message: each
// later message of the read filter, waking or quiet, restarts the settle,
// and the batch comes once the settle runs out or the wait ends.
func (c *Consumers) Next(ctx context.Context, consumer string, r Request) (Batch, error) {
	if r.Settle > 0 && r.Wait <= 0 {
		return Batch{}, ErrSettleWithoutWait
	}
	if err := c.mayRead(ctx, consumer); err != nil {
		return Batch{}, err
	}
	limit := DefaultLimit
	if r.Limit > 0 {
		limit = min(r.Limit, MaxLimit)
	}
	wait := min(max(r.Wait, 0), MaxWait)
	if r.Settle > 0 {
		return c.settle(ctx, consumer, r.Ack, limit, wait, min(r.Settle, wait))
	}

	var timeout <-chan time.Time
	for {
		// Take the signal before reading, or a message stored in between
		// would not wake this wait.
		changed := c.store.Changed()
		b, err := c.store.fetch(ctx, consumer, r.Ack, limit, wait > 0)
		if err != nil || len(b.Items) > 0 || b.Gap || wait == 0 {
			return b, err
		}
		if timeout == nil {
			timeout = c.clock.After(wait)
		}
		select {
		case <-changed:
		case <-timeout:
			// Read once more: a quiet message stored during the wait counts
			// in pending, and one that wakes is returned.
			return c.store.fetch(ctx, consumer, r.Ack, limit, true)
		case <-ctx.Done():
			return Batch{}, ctx.Err()
		}
	}
}

// ErrSettleWithoutWait refuses a settle with no wait to settle within.
var ErrSettleWithoutWait = errors.New("settle_seconds needs wait_seconds: a settle only extends a wait, so pass both")

// settle is Next's wait with a settle. It watches the pending messages
// without delivering them, and fetches the batch once, at the end. The
// ack is saved by that fetch, so a cancelled settle saves none.
func (c *Consumers) settle(ctx context.Context, consumer string, ack int64, limit int, wait, settle time.Duration) (Batch, error) {
	timeout := c.clock.After(wait)
	var quiet <-chan time.Time
	var top int64 // the newest message the settle has seen
	for {
		// Take the signal before reading, as in Next.
		changed := c.store.Changed()
		p, err := c.store.pending(ctx, consumer, ack)
		if err != nil {
			return Batch{}, err
		}
		if p.Lost > 0 {
			return c.store.fetch(ctx, consumer, ack, limit, true)
		}
		if len(p.Chats) > 0 && p.Last > top {
			quiet, top = c.clock.After(settle), p.Last
		}
		select {
		case <-changed:
		case <-quiet:
			return c.store.fetch(ctx, consumer, ack, limit, true)
		case <-timeout:
			return c.store.fetch(ctx, consumer, ack, limit, true)
		case <-ctx.Done():
			return Batch{}, ctx.Err()
		}
	}
}

// mayRead refuses, under watch_all, a consumer that never chose its
// chats. It runs before any message reaches the agent: a warning that came
// with the messages would come after every chat was already read.
func (c *Consumers) mayRead(ctx context.Context, consumer string) error {
	if !c.scope.All {
		return nil
	}
	chosen, err := c.store.ChatsChosen(ctx, consumer)
	if err != nil {
		return err
	}
	if !chosen {
		return fmt.Errorf("watch_all is on, so consumer %q would read every chat of this account; "+
			"choose its chats first with set_feed_filter(consumer=%q, chat_ids=[...]), or chat_ids=[] to read every chat on purpose",
			consumer, consumer)
	}
	return nil
}

// Health says where a consumer stands without fetching, acknowledging or
// creating anything; a consumer that does not exist yet answers as a new
// one would read. Under watch_all a consumer that has not chosen its chats
// gets zero counts: they would tell it about every chat of the account.
func (c *Consumers) Health(ctx context.Context, consumer string) (Health, error) {
	h, chosen, err := c.store.health(ctx, consumer)
	if err != nil {
		return Health{}, err
	}
	if c.scope.All && !chosen {
		h.Pending, h.PendingWaking, h.Lost, h.DeadLetters = 0, 0, 0, 0
	}
	return h, nil
}

// SetFilter changes what a consumer reads and what wakes it, as
// Store.SetFilter describes. Chats must already be resolved and inside the
// scope.
func (c *Consumers) SetFilter(ctx context.Context, consumer string, change FilterChange) (Filter, int64, error) {
	return c.store.SetFilter(ctx, consumer, change)
}
