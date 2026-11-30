package feed

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/itskamol/telegram-mcp-go/internal/storage"
)

// Notice is one line of `telegram-mcp watch`: a chat has new or edited
// messages that wake the consumer. It carries ids only; the agent reads the
// messages, and acknowledges them, through get_new_messages.
type Notice struct {
	ChatID  int64 `json:"chat_id"`
	FirstID int   `json:"first_id"`
	LastID  int   `json:"last_id"`
	// Count is the number of waking messages; FirstID and LastID span them.
	Count int `json:"count"`
	// Edits counts the messages of Count that are edited versions; an
	// edit is announced like a new message.
	Edits int `json:"edits"`
	// Quiet counts the messages of this chat the next read holds that the
	// wake filter would not wake on. It is always 0 with wake "all".
	Quiet int `json:"quiet"`
}

// LossNotice is the line `telegram-mcp watch` prints when messages the
// consumer would have read expired before it acknowledged them: the next
// get_new_messages answers at once with gap and the same lost. It comes
// when a loss appears or grows, ahead of any chat line, and is not
// repeated on its own until the consumer acknowledges past it.
type LossNotice struct {
	Lost int64 `json:"lost"`
}

// Watcher prints a Notice line whenever the buffer gains messages, and a
// LossNotice line when the consumer has a new loss. It is
// a doorbell, not a delivery channel: it never writes to the database and
// never acknowledges anything, so delivery stays with the consumer's
// server-side offset.
//
// It runs in its own process next to the server and reads the database
// read-only. Another process cannot be pushed to, so it checks PRAGMA
// data_version every Every (about 3 µs of CPU; the value lives in the
// WAL-index header in -shm, no disk read) and queries only on a change.
type Watcher struct {
	Path     string
	Account  string
	Consumer string
	Every    time.Duration // data_version check interval
	// Stale re-announces messages the consumer has not acknowledged for
	// this long, so an agent that died mid-batch is woken again.
	Stale time.Duration
	// Settle, when above zero, holds a burst back: after the first waking
	// message the lines wait until no message of the consumer's read filter,
	// waking or quiet, has arrived for Settle; each one restarts it, as in
	// get_new_messages. MaxWait caps the hold from the first waking message,
	// so a chat that never goes quiet still prints. See CheckSettle.
	Settle, MaxWait time.Duration
	// WatchAll is the server's watch_all: a consumer that has not chosen
	// its chats is told nothing, as get_new_messages refuses it.
	WatchAll bool
	// Clock times the settle; nil is SystemClock.
	Clock Clock
	Out   io.Writer
	Log   *slog.Logger

	// first is the database file as it was when Run began, if it existed.
	first os.FileInfo
}

// errReopen means the database file is missing or was replaced: a
// connection keeps reading the old, unlinked inode forever otherwise.
var errReopen = errors.New("database file missing or replaced")

// Run watches until ctx ends. It waits for a missing database or missing
// feed tables instead of failing; it returns an error only when Out can no
// longer be written (the reader of the pipe is gone).
func (w *Watcher) Run(ctx context.Context) error {
	if err := CheckSettle(w.Settle, w.MaxWait); err != nil {
		return err
	}
	if w.Clock == nil {
		w.Clock = SystemClock
	}
	w.first, _ = os.Stat(w.Path)
	for ctx.Err() == nil {
		err := w.follow(ctx)
		var we writeError
		if errors.As(err, &we) {
			return we.err
		}
		if err != nil && !errors.Is(err, errReopen) && ctx.Err() == nil {
			w.Log.Warn("watch: reopening the database", "err", err)
		}
		select {
		case <-time.After(w.Every):
		case <-ctx.Done():
		}
	}
	return nil
}

// cursor is the state of one open database.
type cursor struct {
	hw        int64 // highest seq announced
	floor     int64 // seq the consumer started from; a stale reset never goes below it
	committed int64 // consumer's acknowledged seq at the last check
	since     time.Time
	lost      int64 // the loss last announced, 0 once acknowledged past

	// A settle in progress: quiet fires once the chats were quiet for
	// Settle, capped at MaxWait; both are nil when none is. top is the
	// newest message of the read filter it has seen.
	quiet, capped <-chan time.Time
	top           int64
}

func (c *cursor) settling() bool { return c.quiet != nil }

// CheckSettle refuses settle values watch cannot honour. A settle of 0
// is no settle, whatever the max wait.
func CheckSettle(settle, maxWait time.Duration) error {
	switch {
	case settle < 0:
		return fmt.Errorf("--settle %v is negative: use 0 for no settle, or a duration such as 30s", settle)
	case settle == 0:
		return nil
	case maxWait <= 0:
		return fmt.Errorf("--max-wait %v must be above zero: it caps how long a settle holds a line back", maxWait)
	case settle > maxWait:
		return fmt.Errorf("--settle %v is longer than --max-wait %v: every line would come at --max-wait; lower --settle or raise --max-wait", settle, maxWait)
	}
	return nil
}

func (w *Watcher) follow(ctx context.Context) error {
	opened, err := os.Stat(w.Path)
	if err != nil {
		return errReopen // not created yet: wait
	}
	db, err := storage.OpenReadOnly(w.Path)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx) // pinned: data_version is per connection
	if err != nil {
		return err
	}
	defer conn.Close()

	c, err := w.start(ctx, conn, w.first != nil && os.SameFile(w.first, opened))
	if err != nil {
		return err
	}
	tick := time.NewTicker(w.Every)
	defer tick.Stop()
	seen := int64(-1)
	for {
		if now, err := os.Stat(w.Path); err != nil || !os.SameFile(opened, now) {
			return errReopen
		}
		var v int64
		if err := conn.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&v); err != nil {
			return err
		}
		if v != seen {
			seen = v
			if err := w.changed(ctx, conn, &c); err != nil {
				return err
			}
		}
		if err := w.restale(ctx, conn, &c); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		case <-c.quiet:
			if err := w.settled(ctx, conn, &c); err != nil {
				return err
			}
		case <-c.capped:
			if err := w.settled(ctx, conn, &c); err != nil {
				return err
			}
		}
	}
}

// start picks where announcing begins: from the consumer's acknowledged
// offset if it exists (so unacknowledged messages are announced at once).
// A new consumer on the file that existed when watch started hears only
// about new messages; on a file created or replaced since, everything in
// it is new, so it starts from zero.
func (w *Watcher) start(ctx context.Context, conn *sql.Conn, original bool) (cursor, error) {
	r, err := readConsumer(ctx, conn, w.Account, w.Consumer)
	if err != nil {
		return cursor{}, err
	}
	committed := r.Committed
	if !r.Known && original {
		if committed, err = w.counter(ctx, conn); err != nil {
			return cursor{}, err
		}
	}
	return cursor{hw: committed, floor: committed, committed: committed, since: time.Now()}, nil
}

// announce prints one Notice per chat for messages after the high-water
// mark, then moves the mark. A counter below the mark means the buffer
// was recreated: start again from the consumer's offset.
func (w *Watcher) announce(ctx context.Context, conn *sql.Conn, c *cursor) error {
	if err := w.rewind(ctx, conn, c); err != nil {
		return err
	}
	// The Consumer module's query, so a line means what get_new_messages
	// would wake on. It returns with its rows closed: the lines are written
	// only after the read transaction ends, or a stuck reader of Out would
	// keep it open and starve the server's checkpoints.
	p, err := pendingAfter(ctx, conn, w.Account, w.Consumer, c.hw, w.WatchAll)
	if err != nil {
		return err
	}
	if p.Lost > 0 && p.Lost != c.lost {
		if err := w.emit(LossNotice{Lost: p.Lost}); err != nil {
			return err
		}
	}
	c.lost = p.Lost
	for _, ch := range p.Chats {
		n := Notice{ChatID: ch.ChatID, FirstID: ch.FirstID, LastID: ch.LastID, Count: ch.Count, Edits: ch.Edits, Quiet: ch.Quiet}
		if err := w.emit(n); err != nil {
			return err
		}
	}
	// Only past waking messages, and only after every line was written:
	// quiet ones stay ahead of the mark, so a wake filter changed to all
	// still announces them.
	c.hw = p.Top
	return nil
}

// rewind starts again from the consumer's offset when the counter is below
// the high-water mark: the buffer was recreated.
func (w *Watcher) rewind(ctx context.Context, conn *sql.Conn, c *cursor) error {
	counter, err := w.counter(ctx, conn)
	if err != nil {
		return err
	}
	if counter < c.hw {
		c.hw, c.floor = c.committed, 0
		if c.hw > counter {
			c.hw = 0
		}
	}
	return nil
}

// changed handles a commit by another process. Without a settle it
// announces at once. With one, the first waking message after the mark
// starts the settle and the max wait, and any newer message of the read
// filter restarts the settle; the lines come from settled. A new loss
// prints at once, ending any settle. The rule is the one get_new_messages
// settles by (Consumers.settle).
func (w *Watcher) changed(ctx context.Context, conn *sql.Conn, c *cursor) error {
	if w.Settle <= 0 {
		return w.announce(ctx, conn, c)
	}
	if err := w.rewind(ctx, conn, c); err != nil {
		return err
	}
	p, err := pendingAfter(ctx, conn, w.Account, w.Consumer, c.hw, w.WatchAll)
	if err != nil {
		return err
	}
	if p.Lost == 0 {
		c.lost = 0
	}
	switch {
	case p.Lost > 0 && p.Lost != c.lost:
		// A loss ends a settle at once, as in get_new_messages.
		return w.settled(ctx, conn, c)
	case !c.settling() && len(p.Chats) > 0:
		c.quiet, c.capped, c.top = w.Clock.After(w.Settle), w.Clock.After(w.MaxWait), p.Last
	case c.settling() && p.Last > c.top:
		c.quiet, c.top = w.Clock.After(w.Settle), p.Last
	}
	return nil
}

// settled ends a settle, quiet or capped, with the lines of everything
// waking after the mark.
func (w *Watcher) settled(ctx context.Context, conn *sql.Conn, c *cursor) error {
	c.quiet, c.capped = nil, nil
	return w.announce(ctx, conn, c)
}

// restale rolls the high-water mark back to the consumer's offset when
// announced messages stay unacknowledged for Stale, so they are announced
// again in the same Notice format.
func (w *Watcher) restale(ctx context.Context, conn *sql.Conn, c *cursor) error {
	r, err := readConsumer(ctx, conn, w.Account, w.Consumer)
	if err != nil {
		return err
	}
	committed := r.Committed
	if !r.Known {
		committed = c.floor
	}
	committed = max(committed, c.floor)
	switch {
	case committed >= c.hw:
		// All handled; the agent may even have read past what was
		// announced, which must not be announced again.
		c.hw, c.committed, c.since = committed, committed, time.Now()
	case committed != c.committed:
		c.committed, c.since = committed, time.Now() // progress: wait again
	case time.Since(c.since) >= w.Stale:
		c.hw, c.since, c.lost = committed, time.Now(), 0 // the reminder repeats a loss too
		if c.settling() {
			// A new burst is settling: its line, now from the offset, will
			// carry the reminder too, instead of a line in the middle of it.
			return nil
		}
		return w.announce(ctx, conn, c)
	}
	return nil
}

func (w *Watcher) counter(ctx context.Context, conn *sql.Conn) (int64, error) {
	var v int64
	err := conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM feed_counter WHERE account = ?`, w.Account).Scan(&v)
	if isNoTable(err) {
		return 0, nil // the server has not watched anything yet
	}
	return v, err
}

// writeError marks a failed write to Out, which ends Run.
type writeError struct{ err error }

func (e writeError) Error() string { return e.err.Error() }

// emit writes one line in a single Write: on a pipe, writes up to
// PIPE_BUF (512 bytes on macOS) are atomic, and a Notice is under 110
// bytes, a LossNotice under 30.
func (w *Watcher) emit(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := w.Out.Write(append(line, '\n')); err != nil {
		return writeError{err}
	}
	return nil
}

// isNoTable reports a missing table, which means the server has not
// created the feed yet. SQLite gives it the generic SQLITE_ERROR code,
// shared with syntax errors and others, so the message is checked too;
// SQLITE_BUSY, I/O errors and anything not from SQLite never match.
func isNoTable(err error) bool { return isSQLiteError(err, "no such table") }

// isNoColumn reports a column a server of an older version did not create.
func isNoColumn(err error) bool { return isSQLiteError(err, "no such column") }

func isSQLiteError(err error, msg string) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_ERROR &&
		strings.Contains(se.Error(), msg)
}
