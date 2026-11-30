package feed

import (
	"context"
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
}

// Next acknowledges up to r.Ack, then returns the consumer's next batch,
// waiting as r asks; a pending loss (Batch.Gap) ends the wait like a
// message does. A wait that ends with nothing returns an empty batch;
// a cancelled one returns the context's error.
func (c *Consumers) Next(ctx context.Context, consumer string, r Request) (Batch, error) {
	if err := c.mayRead(ctx, consumer); err != nil {
		return Batch{}, err
	}
	limit := DefaultLimit
	if r.Limit > 0 {
		limit = min(r.Limit, MaxLimit)
	}
	wait := min(max(r.Wait, 0), MaxWait)

	var timeout <-chan time.Time
	for {
		// Take the signal before reading, or a message stored in between
		// would not wake this wait.
		changed := c.store.Changed()
		b, err := c.store.Fetch(ctx, consumer, r.Ack, limit)
		if err != nil || len(b.Items) > 0 || b.Gap || wait == 0 {
			return b, err
		}
		if timeout == nil {
			timeout = c.clock.After(wait)
		}
		select {
		case <-changed:
		case <-timeout:
			return b, nil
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

// SetFilter changes what a consumer reads; see Store.SetFilter. Chats
// must already be resolved and inside the scope.
func (c *Consumers) SetFilter(ctx context.Context, consumer string, chats *[]int64, direction string) (Filter, int64, error) {
	return c.store.SetFilter(ctx, consumer, chats, direction)
}
