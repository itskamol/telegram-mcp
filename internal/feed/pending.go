package feed

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Querier is a connection the pending query reads through: the store's
// database or transaction, or the read-only connection of
// `telegram-mcp watch`.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Offset is a consumer's acknowledged position. Known is false when the
// consumer has no row yet.
type Offset struct {
	Committed int64
	Known     bool
}

// ChatPending is what one chat holds for a consumer: the messages that wake
// it since a given seq, and the quiet ones its next read holds with them.
type ChatPending struct {
	ChatID int64
	// FirstID and LastID are the Telegram ids of the first and last waking
	// message.
	FirstID, LastID int
	// Count is the number of waking messages; Edits how many of them are
	// edited versions.
	Count, Edits int
	// Quiet is the number of messages of this chat after the acknowledged
	// offset that the wake filter does not let wake the consumer.
	Quiet int
}

// Pending is what a consumer has pending, as get_new_messages sees it.
type Pending struct {
	Offset
	// Chats lists the chats with a waking message after the given seq, in
	// the order their first waking message arrived.
	Chats []ChatPending
	// Top is the highest seq of those waking messages, or the given seq if
	// there are none.
	Top int64
	// Last is the highest seq of any message of the read filter after the
	// acknowledged offset, waking or quiet, or 0 if there is none: a settle
	// restarts whenever it grows.
	Last int64
	// Waking counts the waking messages after the given seq, over every
	// chat; Quiet the quiet ones after the acknowledged offset.
	Waking, Quiet int
	// Lost is the consumer's unacknowledged loss, which ends a wait or a
	// settle like a waking message.
	Lost int64
}

// consumerRow is a consumer as a database of any version stores it: its
// offsets, its loss, whether it chose its chats, and its filter. It holds
// the ack rule, so every reader applies it the same way.
type consumerRow struct {
	Offset
	delivered         int64
	lost, lostThrough int64
	chosen            bool
	lastRead          int64
	filter            filterRow
	// directed is false on a database older than the direction column,
	// which has no feed_messages.out either; wakeable is false on one older
	// than the wake columns, which has no mentions_me, reply_to_me or
	// from_id either.
	directed, wakeable bool
}

// consumerSelects are the consumer columns of each schema version, newest
// first, in the order the store's added list adds them. Only
// `telegram-mcp watch` meets an older one: the store migrates its database
// when it opens it. Columns of feed_messages were always added before the
// consumer column that uses them, so a consumer column proves its message
// columns. A consumer from before chats_chosen counts as having chosen, as
// the migration fills it in.
var consumerSelects = []struct {
	columns            string
	directed, wakeable bool
}{
	{`committed, delivered, chat_ids, direction, chats_chosen, lost, lost_through, wake, wake_from, last_read`, true, true},
	{`committed, delivered, chat_ids, direction, chats_chosen, lost, lost_through, wake, wake_from`, true, true},
	{`committed, delivered, chat_ids, direction, chats_chosen, lost, lost_through`, true, false},
	{`committed, delivered, chat_ids, direction, chats_chosen`, true, false},
	{`committed, delivered, chat_ids, direction`, true, false},
	{`committed, delivered, chat_ids`, false, false},
	{`committed, delivered`, false, false},
}

// dest is where each consumer column scans to.
func (r *consumerRow) dest(columns string) []any {
	to := map[string]any{
		"committed": &r.Committed, "delivered": &r.delivered, "lost": &r.lost, "lost_through": &r.lostThrough,
		"chats_chosen": &r.chosen, "last_read": &r.lastRead,
		"chat_ids": &r.filter.chats, "direction": &r.filter.direction, "wake": &r.filter.wake, "wake_from": &r.filter.wakeFrom,
	}
	var d []any
	for _, c := range strings.Split(columns, ", ") {
		d = append(d, to[c])
	}
	return d
}

// readConsumer reads a consumer. A consumer without a row, or a database
// without the feed, reads as a new consumer would: every chat, both
// directions, waking for every message, chats not chosen.
func readConsumer(ctx context.Context, q Querier, account, consumer string) (consumerRow, error) {
	for _, sel := range consumerSelects {
		r := consumerRow{filter: newFilterRow(), directed: sel.directed, wakeable: sel.wakeable}
		r.chosen = !strings.Contains(sel.columns, "chats_chosen") // read below when the column exists
		err := q.QueryRowContext(ctx, `SELECT `+sel.columns+` FROM feed_consumers WHERE account = ? AND name = ?`,
			account, consumer).Scan(r.dest(sel.columns)...)
		switch {
		case isNoColumn(err):
			continue
		case errors.Is(err, sql.ErrNoRows):
			r.chosen = false
			return r, nil
		case isNoTable(err):
			return consumerRow{filter: newFilterRow()}, nil
		case err != nil:
			return consumerRow{}, err
		}
		r.Known = true
		return r, nil
	}
	return consumerRow{filter: newFilterRow()}, nil
}

// acknowledge applies an ack in memory: one ahead of what was delivered is
// refused, and the committed offset never goes back.
func (r *consumerRow) acknowledge(ack int64) error {
	if ack > r.delivered {
		return ErrAckAhead
	}
	r.Committed = max(r.Committed, ack)
	return nil
}

// loss is the consumer's unacknowledged loss: once acknowledged past the
// last lost seq, it is gone.
func (r consumerRow) loss() int64 {
	if r.Committed >= r.lostThrough {
		return 0
	}
	return r.lost
}

// mustChoose reports, under watch_all, a consumer that never chose its
// chats: it is told nothing, or it would hear of every chat.
func (r consumerRow) mustChoose(watchAll bool) bool { return watchAll && !r.chosen }

// reads is the consumer's read filter as an SQL condition and its
// arguments.
func (r consumerRow) reads() (string, []any) {
	where, args := inChats, []any{r.filter.chats, r.filter.chats}
	if r.directed {
		where += ` AND ` + inDirection
		args = append(args, r.filter.direction, r.filter.direction)
	}
	return where, args
}

// wakes is the consumer's wake filter as an SQL expression and its
// arguments. Waking for every message names no column, so it also works on
// a database without the wake columns.
func (r consumerRow) wakes() (string, []any) {
	if !r.wakeable || r.filter.wake == WakeAll {
		return `1`, nil
	}
	return wakes, []any{r.filter.wake, r.filter.wakeFrom}
}

// pendingAfter reads consumer and what it has pending; see
// consumerRow.pending. Under watchAll a consumer that has not chosen its
// chats has nothing pending, loss included, as get_new_messages refuses it.
func pendingAfter(ctx context.Context, q Querier, account, consumer string, after int64, watchAll bool) (Pending, error) {
	r, err := readConsumer(ctx, q, account, consumer)
	if err != nil {
		return Pending{}, err
	}
	if r.mustChoose(watchAll) {
		return Pending{Offset: r.Offset, Top: after}, nil
	}
	return r.pending(ctx, q, account, after)
}

// pending is the one pending query: per chat, the waking messages after seq
// after (and after the acknowledged offset), and the quiet messages after
// the acknowledged offset. It reads in one statement and closes its rows
// before returning, so on a plain connection the caller holds no read
// transaction afterwards. Missing feed tables read as nothing pending.
func (r consumerRow) pending(ctx context.Context, q Querier, account string, after int64) (Pending, error) {
	fresh := max(after, r.Committed)
	p := Pending{Offset: r.Offset, Top: after, Lost: r.loss()}
	read, readArgs := r.reads()
	wake, wakeArgs := r.wakes()
	args := append(append(wakeArgs, fresh, account, r.Committed), readArgs...)
	rows, err := q.QueryContext(ctx, `
		SELECT chat_id,
			COALESCE(MIN(CASE WHEN w AND fresh THEN message_id END), 0),
			COALESCE(MAX(CASE WHEN w AND fresh THEN message_id END), 0),
			COALESCE(SUM(w AND fresh), 0),
			COALESCE(SUM(w AND fresh AND edit_date > 0), 0),
			COALESCE(SUM(NOT w), 0),
			COALESCE(MAX(CASE WHEN w AND fresh THEN seq END), 0),
			MAX(seq)
		FROM (SELECT chat_id, message_id, edit_date, seq, (`+wake+`) AS w, seq > ? AS fresh
			FROM feed_messages WHERE account = ? AND seq > ? AND `+read+`)
		GROUP BY chat_id
		ORDER BY MIN(CASE WHEN w AND fresh THEN seq END)`, args...)
	if isNoTable(err) {
		return p, nil
	}
	if err != nil {
		return Pending{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var c ChatPending
		var top, last int64
		if err := rows.Scan(&c.ChatID, &c.FirstID, &c.LastID, &c.Count, &c.Edits, &c.Quiet, &top, &last); err != nil {
			return Pending{}, err
		}
		p.Last = max(p.Last, last)
		p.Waking += c.Count
		p.Quiet += c.Quiet
		if c.Count == 0 {
			continue // quiet messages alone wake nobody
		}
		p.Chats = append(p.Chats, c)
		p.Top = max(p.Top, top)
	}
	return p, rows.Err()
}
