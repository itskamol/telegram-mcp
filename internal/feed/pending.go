package feed

import (
	"context"
	"database/sql"
	"errors"
)

// Querier is a connection the pending query reads through, such as the
// read-only connection of `telegram-mcp watch`.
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
}

// consumerRow is a consumer's offset and filter as a database of any
// version stores them.
type consumerRow struct {
	Offset
	filter filterRow
	// directed is false on a database older than the direction column,
	// which has no feed_messages.out either; wakeable is false on one older
	// than the wake columns, which has no mentions_me, reply_to_me or
	// from_id either.
	directed, wakeable bool
}

// consumerSelects are the consumer columns of each schema version, newest
// first. Columns of feed_messages were always added before the consumer
// column that uses them, so a consumer column proves its message columns.
var consumerSelects = []struct {
	columns            string
	directed, wakeable bool
}{
	{`committed, ` + filterColumns, true, true},
	{`committed, chat_ids, direction`, true, false},
	{`committed, chat_ids`, false, false},
	{`committed`, false, false},
}

// readConsumer reads a consumer's offset and filter. A database of an older
// server lacks some of the filter; what it lacks reads as the default.
func readConsumer(ctx context.Context, q Querier, account, consumer string) (consumerRow, error) {
	for _, sel := range consumerSelects {
		r := consumerRow{filter: newFilterRow(), directed: sel.directed, wakeable: sel.wakeable}
		dest := append([]any{&r.Committed}, r.filter.dest()...)[:countColumns(sel.columns)]
		err := q.QueryRowContext(ctx, `SELECT `+sel.columns+` FROM feed_consumers WHERE account = ? AND name = ?`,
			account, consumer).Scan(dest...)
		switch {
		case isNoColumn(err):
			continue
		case errors.Is(err, sql.ErrNoRows):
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

// countColumns counts the comma-separated columns of a select list.
func countColumns(cols string) int {
	n := 1
	for _, c := range cols {
		if c == ',' {
			n++
		}
	}
	return n
}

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

// readOffset reads a consumer's acknowledged offset.
func readOffset(ctx context.Context, q Querier, account, consumer string) (Offset, error) {
	r, err := readConsumer(ctx, q, account, consumer)
	return r.Offset, err
}

// pendingAfter reads what consumer has pending: per chat, the waking
// messages after seq after (and after its acknowledged offset), and the
// quiet messages after the acknowledged offset. It reads in one statement
// and closes its rows before returning, so the caller holds no read
// transaction afterwards. Missing feed tables read as nothing pending.
func pendingAfter(ctx context.Context, q Querier, account, consumer string, after int64) (Pending, error) {
	r, err := readConsumer(ctx, q, account, consumer)
	if err != nil {
		return Pending{}, err
	}
	fresh := max(after, r.Committed)
	p := Pending{Offset: r.Offset, Top: after}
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
		if c.Count == 0 {
			continue // quiet messages alone wake nobody
		}
		p.Chats = append(p.Chats, c)
		p.Top = max(p.Top, top)
	}
	return p, rows.Err()
}
