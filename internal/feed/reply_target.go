package feed

import (
	"context"
	"sync"
	"time"

	"github.com/gotd/td/tgerr"
)

// Reply targets outside the buffer are fetched from Telegram once, with a
// short timeout, and remembered, so a busy thread costs one request per
// target. A failed fetch leaves the reply with only its id: it is never
// retried within the update and never fails it.
const (
	replyFetchTimeout = 2 * time.Second
	// replyFailTTL is how long a failed fetch is remembered before the same
	// target may be tried again.
	replyFailTTL = time.Minute
	// replyCooldown pauses every fetch after a flood wait or a timeout.
	// Production's flood waiter sleeps a short wait until the deadline, so
	// a timeout may be a flood wait in disguise; either way the next replies
	// must not each spend a full timeout.
	replyCooldown = 30 * time.Second
	// replyCacheSize bounds the remembered targets; the oldest go first.
	replyCacheSize = 512
)

type targetKey struct {
	chat int64
	id   int
}

type cachedTarget struct {
	rec     Record
	found   bool
	expires time.Time // zero: kept until evicted
}

// replyTargets remembers fetched reply targets. It is never locked across
// a request, so one stalled fetch does not hold up other chats.
type replyTargets struct {
	mu        sync.Mutex
	entries   map[targetKey]cachedTarget
	order     []targetKey
	pauseTill time.Time
}

func (c *replyTargets) get(k targetKey, now time.Time) (cachedTarget, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[k]
	if ok && !e.expires.IsZero() && now.After(e.expires) {
		return cachedTarget{}, false
	}
	return e, ok
}

func (c *replyTargets) put(k targetKey, e cachedTarget) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[targetKey]cachedTarget{}
	}
	if _, ok := c.entries[k]; !ok {
		c.order = append(c.order, k)
	}
	c.entries[k] = e
	for len(c.order) > replyCacheSize {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
}

func (c *replyTargets) paused(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Before(c.pauseTill)
}

func (c *replyTargets) pause(until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pauseTill = until
}

// replyTarget finds the message a reply points at: in the buffer, or else
// with one fetch from Telegram. found is false when neither has it.
func (h *Handler) replyTarget(ctx context.Context, chat int64, id int) (Record, bool) {
	if t, found, err := h.Store.Get(ctx, chat, id); err == nil && found {
		return t, true
	}
	k, now := targetKey{chat, id}, time.Now()
	if e, ok := h.targets.get(k, now); ok {
		return e.rec, e.found
	}
	if h.targets.paused(now) {
		return Record{}, false
	}
	fctx, cancel := context.WithTimeout(ctx, h.ReplyTimeout)
	defer cancel()
	m, found, err := h.Service.GetCached(fctx, chat, id)
	if err != nil {
		if ctx.Err() != nil {
			return Record{}, false // shutting down: nothing learned about the target
		}
		if _, flood := tgerr.AsFloodWait(err); flood || fctx.Err() != nil {
			h.targets.pause(time.Now().Add(replyCooldown))
		}
		h.Log.Debug("reply target not fetched", "chat_id", chat, "message_id", id, "err", err)
		h.targets.put(k, cachedTarget{expires: time.Now().Add(replyFailTTL)})
		return Record{}, false
	}
	e := cachedTarget{rec: Record{Message: m}, found: found}
	if !found {
		e.expires = time.Now().Add(replyFailTTL)
	}
	h.targets.put(k, e)
	return e.rec, found
}
