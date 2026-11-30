// Package feed buffers new messages of watched chats so an agent can pull
// them later: Telegram pushes updates, MCP tools can only be pulled.
//
// The buffer keeps the latest version of each message (an UPSERT table,
// not an event log). Every insert or newer edit gets the next value of a
// per-account counter, so consumers read "everything with seq > my
// offset". The counter never goes back: deriving seq from MAX(seq)+1
// would hand a deleted message's seq to the next one, which a consumer
// that already acknowledged that seq would never see.
package feed

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
)

const schema = `
CREATE TABLE IF NOT EXISTS feed_messages (
	account     TEXT    NOT NULL,
	chat_id     INTEGER NOT NULL,
	message_id  INTEGER NOT NULL,
	peer_kind   TEXT    NOT NULL,
	topic_id    INTEGER NOT NULL DEFAULT 0,
	date_unix   INTEGER NOT NULL,
	edit_date   INTEGER NOT NULL DEFAULT 0,
	seq         INTEGER NOT NULL,
	body        TEXT    NOT NULL,
	out         INTEGER NOT NULL DEFAULT 0,
	mentions_me INTEGER NOT NULL DEFAULT 0,
	reply_to_me INTEGER NOT NULL DEFAULT 0,
	from_id     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (account, chat_id, message_id)
);
CREATE INDEX IF NOT EXISTS feed_messages_seq ON feed_messages (account, seq);
CREATE TABLE IF NOT EXISTS feed_counter (
	account        TEXT PRIMARY KEY,
	seq            INTEGER NOT NULL DEFAULT 0,
	-- unused: losses are counted per consumer (feed_consumers.lost)
	pruned_through INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS feed_consumers (
	account   TEXT    NOT NULL,
	name      TEXT    NOT NULL,
	committed INTEGER NOT NULL DEFAULT 0,
	delivered INTEGER NOT NULL DEFAULT 0,
	chat_ids  TEXT    NOT NULL DEFAULT '',
	direction TEXT    NOT NULL DEFAULT 'both',
	chats_chosen INTEGER NOT NULL DEFAULT 0,
	lost         INTEGER NOT NULL DEFAULT 0,
	lost_through INTEGER NOT NULL DEFAULT 0,
	wake      TEXT    NOT NULL DEFAULT 'all',
	wake_from TEXT    NOT NULL DEFAULT '',
	last_read INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (account, name)
);
CREATE TABLE IF NOT EXISTS feed_dead_letters (
	account    TEXT    NOT NULL,
	chat_id    INTEGER NOT NULL,
	message_id INTEGER NOT NULL,
	error      TEXT    NOT NULL,
	at         INTEGER NOT NULL
);
`

// Item is one buffered message as get_new_messages returns it.
type Item struct {
	Seq int64 `json:"seq" jsonschema:"position in the buffer, one counter across all chats and edits; not a message id"`
	// Wakes is never left out, so a quiet message reads as false.
	Wakes bool `json:"wakes" jsonschema:"the consumer's wake filter lets this message end a wait; false marks context that came along"`
	Record
}

// Directions a consumer can read: messages to this account, its own
// messages, or both.
const (
	DirectionIn   = "in"
	DirectionOut  = "out"
	DirectionBoth = "both"
)

// Wake filters: what ends a wait. Every message wakes, or only one for
// this account.
const (
	WakeAll       = "all"
	WakeAddressed = "addressed"
)

// Filter is what a consumer reads of the buffer, and which of it wakes a
// wait. The wake part never hides a message from a read.
type Filter struct {
	ChatIDs   []int64 `json:"chat_ids" jsonschema:"chats this consumer reads; empty means every watched chat"`
	Direction string  `json:"direction" jsonschema:"in (messages to this account), out (its own) or both"`
	Wake      string  `json:"wake" jsonschema:"what ends a wait: all, or addressed (mentions_me, reply_to_me or an incoming private-chat message)"`
	WakeFrom  []int64 `json:"wake_from" jsonschema:"senders whose messages always end a wait"`
}

// FilterChange is a SetFilter call. A nil list or an empty string leaves
// that part as it is.
type FilterChange struct {
	Chats     *[]int64 // empty means every buffered chat
	Direction string
	Wake      string
	WakeFrom  *[]int64 // empty means no sender
}

// Batch is one get_new_messages answer.
type Batch struct {
	Items   []Item `json:"messages"`
	Cursor  int64  `json:"cursor" jsonschema:"pass as ack_cursor once these messages are handled"`
	HasMore bool   `json:"has_more"`
	// Gap means messages this consumer would have read were pruned by
	// retention before it acknowledged them; Lost says how many. Both
	// repeat until an ack moves the cursor past the loss.
	Gap  bool  `json:"gap,omitempty"`
	Lost int64 `json:"lost,omitempty" jsonschema:"how many messages this consumer would have read expired before it acknowledged them"`
	// Pending is set only when a wait ended with no waking message.
	Pending int    `json:"pending,omitempty" jsonschema:"set when a wait ended with no message for the wake filter: how many quiet messages are waiting; call without wait_seconds to read them"`
	Filter  Filter `json:"filter" jsonschema:"what this consumer reads, as set with set_feed_filter"`
}

// Store is the per-account buffer. Every mutation that changes it wakes
// waiters once it is committed, so no caller has to.
type Store struct {
	db      *storage.DB
	account string
	changed *Notifier
	// now stamps a consumer's last read; tests replace it.
	now func() time.Time
}

// Changed returns a channel that is closed at the next committed change.
// Take it before reading the buffer: taking it after could miss a change
// that lands in between.
func (s *Store) Changed() <-chan struct{} { return s.changed.Ready() }

// commit commits tx and wakes waiters if it changed the buffer.
func (s *Store) commit(tx *sql.Tx, changed bool) error {
	if err := tx.Commit(); err != nil {
		return err
	}
	if changed {
		s.changed.Publish()
	}
	return nil
}

// ErrAckAhead means an ack_cursor larger than anything delivered.
var ErrAckAhead = errors.New("ack_cursor was never delivered to this consumer; pass the cursor of the previous answer")

// added lists columns that older versions did not create, with the
// statement that fills them in for existing rows.
var added = []struct{ table, column, ddl, fill string }{
	{"feed_consumers", "chat_ids", `ALTER TABLE feed_consumers ADD COLUMN chat_ids TEXT NOT NULL DEFAULT ''`, ""},
	// Bodies hold out as a JSON boolean that is left out when false:
	// json_extract reads true as 1 and a missing field as NULL.
	{"feed_messages", "out", `ALTER TABLE feed_messages ADD COLUMN out INTEGER NOT NULL DEFAULT 0`,
		`UPDATE feed_messages SET out = COALESCE(json_extract(body, '$.out'), 0)`},
	// After out: watch takes a direction column as proof that out exists.
	{"feed_consumers", "direction", `ALTER TABLE feed_consumers ADD COLUMN direction TEXT NOT NULL DEFAULT 'both'`, ""},
	// Consumers from before the column keep reading as they did.
	{"feed_consumers", "chats_chosen", `ALTER TABLE feed_consumers ADD COLUMN chats_chosen INTEGER NOT NULL DEFAULT 0`,
		`UPDATE feed_consumers SET chats_chosen = 1`},
	// Losses are counted per consumer at prune time. Consumers from
	// before start with none: the old account-wide mark could not tell a
	// real loss from another chat's prune.
	{"feed_consumers", "lost", `ALTER TABLE feed_consumers ADD COLUMN lost INTEGER NOT NULL DEFAULT 0`, ""},
	{"feed_consumers", "lost_through", `ALTER TABLE feed_consumers ADD COLUMN lost_through INTEGER NOT NULL DEFAULT 0`, ""},
	// What a wake filter queries. Rows buffered before read as false and
	// are not backfilled.
	{"feed_messages", "mentions_me", `ALTER TABLE feed_messages ADD COLUMN mentions_me INTEGER NOT NULL DEFAULT 0`, ""},
	{"feed_messages", "reply_to_me", `ALTER TABLE feed_messages ADD COLUMN reply_to_me INTEGER NOT NULL DEFAULT 0`, ""},
	{"feed_messages", "from_id", `ALTER TABLE feed_messages ADD COLUMN from_id INTEGER NOT NULL DEFAULT 0`, ""},
	// Existing consumers keep waking for every message.
	{"feed_consumers", "wake", `ALTER TABLE feed_consumers ADD COLUMN wake TEXT NOT NULL DEFAULT 'all'`, ""},
	{"feed_consumers", "wake_from", `ALTER TABLE feed_consumers ADD COLUMN wake_from TEXT NOT NULL DEFAULT ''`, ""},
	// Unix seconds of the last fetch; consumers from before read as never.
	{"feed_consumers", "last_read", `ALTER TABLE feed_consumers ADD COLUMN last_read INTEGER NOT NULL DEFAULT 0`, ""},
}

// NewStore creates the tables if needed and adds columns that older
// versions did not have.
func NewStore(ctx context.Context, db *storage.DB, account string) (*Store, error) {
	if _, err := db.SQL.ExecContext(ctx, schema); err != nil {
		return nil, fmt.Errorf("feed schema: %w", err)
	}
	for _, c := range added {
		if err := addColumn(ctx, db, c.table, c.column, c.ddl, c.fill); err != nil {
			return nil, fmt.Errorf("feed schema: add %s.%s: %w", c.table, c.column, err)
		}
	}
	return &Store{db: db, account: account, changed: NewNotifier(), now: time.Now}, nil
}

// addColumn adds and fills a column in one transaction, so a crash can
// never leave the column added but unfilled.
func addColumn(ctx context.Context, db *storage.DB, table, column, ddl, fill string) error {
	tx, err := db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var has bool
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) > 0 FROM pragma_table_info(?) WHERE name = ?`,
		table, column).Scan(&has); err != nil || has {
		return err
	}
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return err
	}
	if fill != "" {
		if _, err := tx.ExecContext(ctx, fill); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// inChats is the SQL condition for a consumer's chat filter, stored as a
// JSON array of chat ids; empty means every buffered chat. It takes the
// filter twice.
const inChats = `(? = '' OR chat_id IN (SELECT value FROM json_each(?)))`

// inDirection is the SQL condition for a consumer's direction. It takes
// the direction twice.
const inDirection = `(? = 'both' OR out = (? = 'out'))`

// wakes is the SQL condition for a consumer's wake filter: every message,
// or one that mentions or replies to this account, an incoming message of
// a private chat, or one from a listed sender. It takes the wake filter and
// the sender list.
const wakes = `(? = 'all' OR mentions_me = 1 OR reply_to_me = 1 OR (peer_kind = 'user' AND out = 0)
	OR from_id IN (SELECT value FROM json_each(NULLIF(?, ''))))`

// SetFilter changes what a consumer reads and returns the result with the
// consumer's acknowledged offset. A nil chats or an empty direction leaves
// that part as it is; an empty chats list means every buffered chat.
//
// A new filter applies after the acknowledged offset only: messages not
// acknowledged yet are delivered under it, acknowledged ones never come
// back, even if the filter skipped them. One offset serves every chat and
// direction, so bringing those back would mean delivering everything
// after them again.
func (s *Store) SetFilter(ctx context.Context, consumer string, chats *[]int64, direction string) (Filter, int64, error) {
	return s.ChangeFilter(ctx, consumer, FilterChange{Chats: chats, Direction: direction})
}

// ChangeFilter is SetFilter with the wake filter too.
func (s *Store) ChangeFilter(ctx context.Context, consumer string, c FilterChange) (Filter, int64, error) {
	if err := CheckDirection(c.Direction); err != nil {
		return Filter{}, 0, err
	}
	if err := CheckWake(c.Wake); err != nil {
		return Filter{}, 0, err
	}
	tx, err := s.db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return Filter{}, 0, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO feed_consumers (account, name) VALUES (?, ?)`,
		s.account, consumer); err != nil {
		return Filter{}, 0, err
	}
	set := func(column string, v any) error {
		_, err := tx.ExecContext(ctx, `UPDATE feed_consumers SET `+column+` = ? WHERE account = ? AND name = ?`,
			v, s.account, consumer)
		return err
	}
	if c.Chats != nil {
		if err := set("chat_ids", idList(*c.Chats)); err != nil {
			return Filter{}, 0, err
		}
		if err := set("chats_chosen", 1); err != nil {
			return Filter{}, 0, err
		}
	}
	if c.Direction != "" {
		if err := set("direction", c.Direction); err != nil {
			return Filter{}, 0, err
		}
	}
	if c.Wake != "" {
		if err := set("wake", c.Wake); err != nil {
			return Filter{}, 0, err
		}
	}
	if c.WakeFrom != nil {
		if err := set("wake_from", idList(*c.WakeFrom)); err != nil {
			return Filter{}, 0, err
		}
	}
	var committed int64
	var row filterRow
	if err := tx.QueryRowContext(ctx, `SELECT committed, `+filterColumns+` FROM feed_consumers WHERE account = ? AND name = ?`,
		s.account, consumer).Scan(append([]any{&committed}, row.dest()...)...); err != nil {
		return Filter{}, 0, err
	}
	f, err := row.filter()
	if err != nil {
		return Filter{}, 0, err
	}
	return f, committed, tx.Commit()
}

// ChatsChosen reports whether a consumer's chats were ever set, even to
// "every chat". Under watch_all a consumer must choose before it reads,
// so that an agent started for one chat does not get all of them.
func (s *Store) ChatsChosen(ctx context.Context, consumer string) (bool, error) {
	var chosen bool
	err := s.db.SQL.QueryRowContext(ctx, `SELECT chats_chosen FROM feed_consumers WHERE account = ? AND name = ?`,
		s.account, consumer).Scan(&chosen)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return chosen, err
}

// CheckDirection accepts a direction, or "" for "leave it as it is".
func CheckDirection(d string) error {
	switch d {
	case "", DirectionIn, DirectionOut, DirectionBoth:
		return nil
	}
	return fmt.Errorf("direction must be %s, %s or %s", DirectionIn, DirectionOut, DirectionBoth)
}

// CheckWake accepts a wake filter, or "" for "leave it as it is".
func CheckWake(w string) error {
	switch w {
	case "", WakeAll, WakeAddressed:
		return nil
	}
	return fmt.Errorf("wake must be %s or %s", WakeAll, WakeAddressed)
}

// idList stores a list of ids as a JSON array, or "" when it is empty.
func idList(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	b, _ := json.Marshal(ids) // a list of integers always encodes
	return string(b)
}

// filterColumns are a consumer's filter as filterRow scans them.
const filterColumns = `chat_ids, direction, wake, wake_from`

// filterRow is a consumer's filter as stored; a consumer without a row
// reads every chat, both directions, and wakes for every message.
type filterRow struct{ chats, direction, wake, wakeFrom string }

func newFilterRow() filterRow { return filterRow{direction: DirectionBoth, wake: WakeAll} }

func (r *filterRow) dest() []any { return []any{&r.chats, &r.direction, &r.wake, &r.wakeFrom} }

// filter decodes the stored lists.
func (r filterRow) filter() (Filter, error) {
	f := Filter{ChatIDs: []int64{}, Direction: r.direction, Wake: r.wake, WakeFrom: []int64{}}
	if r.chats != "" {
		if err := json.Unmarshal([]byte(r.chats), &f.ChatIDs); err != nil {
			return Filter{}, fmt.Errorf("consumer chat_ids: %w", err)
		}
	}
	if r.wakeFrom != "" {
		if err := json.Unmarshal([]byte(r.wakeFrom), &f.WakeFrom); err != nil {
			return Filter{}, fmt.Errorf("consumer wake_from: %w", err)
		}
	}
	return f, nil
}

// Upsert stores a message without feed context; see UpsertRecord.
func (s *Store) Upsert(ctx context.Context, peerKind string, topicID int, m tele.Message, dateUnix int) (bool, error) {
	return s.UpsertRecord(ctx, peerKind, topicID, Record{Message: m}, dateUnix)
}

// UpsertRecord stores a new message or a newer edit of one and reports
// whether the buffer changed. Redelivery of the same version changes
// nothing and takes no seq.
func (s *Store) UpsertRecord(ctx context.Context, peerKind string, topicID int, m Record, dateUnix int) (bool, error) {
	body, err := json.Marshal(m)
	if err != nil {
		return false, err
	}
	tx, err := s.db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	next, err := s.counter(ctx, tx)
	if err != nil {
		return false, err
	}
	next++
	res, err := tx.ExecContext(ctx, `
		INSERT INTO feed_messages (account, chat_id, message_id, peer_kind, topic_id, date_unix, edit_date, seq, body, out,
			mentions_me, reply_to_me, from_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (account, chat_id, message_id) DO UPDATE
			SET body = excluded.body, edit_date = excluded.edit_date, seq = excluded.seq,
				mentions_me = excluded.mentions_me, reply_to_me = excluded.reply_to_me, from_id = excluded.from_id
			WHERE excluded.edit_date > feed_messages.edit_date`,
		s.account, m.ChatID, m.ID, peerKind, topicID, dateUnix, m.EditDate, next, string(body), m.Out,
		m.MentionsMe, m.ReplyToMe, m.FromID)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil // same version again: leave the counter alone
	}
	if _, err := tx.ExecContext(ctx, `UPDATE feed_counter SET seq = ? WHERE account = ?`, next, s.account); err != nil {
		return false, err
	}
	if err := s.commit(tx, true); err != nil {
		return false, err
	}
	return true, nil
}

// Get returns one buffered message, if it is there.
func (s *Store) Get(ctx context.Context, chatID int64, messageID int) (Record, bool, error) {
	var body string
	err := s.db.SQL.QueryRowContext(ctx, `SELECT body FROM feed_messages WHERE account = ? AND chat_id = ? AND message_id = ?`,
		s.account, chatID, messageID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	var r Record
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		return Record{}, false, err
	}
	return r, true, nil
}

func (s *Store) counter(ctx context.Context, tx *sql.Tx) (int64, error) {
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO feed_counter (account) VALUES (?)`, s.account); err != nil {
		return 0, err
	}
	var seq int64
	err := tx.QueryRowContext(ctx, `SELECT seq FROM feed_counter WHERE account = ?`, s.account).Scan(&seq)
	return seq, err
}

// DeleteChannel removes messages of one channel or supergroup.
func (s *Store) DeleteChannel(ctx context.Context, chatID int64, ids []int) (bool, error) {
	return s.delete(ctx, `chat_id = ?`, chatID, ids)
}

// DeleteNonChannel removes messages of private chats and basic groups.
// Their ids are unique per account, so Telegram names no chat; channels
// number messages per channel and must not be touched by these ids.
func (s *Store) DeleteNonChannel(ctx context.Context, ids []int) (bool, error) {
	return s.delete(ctx, `peer_kind <> ?`, storage.KindChannel, ids)
}

func (s *Store) delete(ctx context.Context, where string, arg any, ids []int) (bool, error) {
	if len(ids) == 0 {
		return false, nil
	}
	tx, err := s.db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var removed int64
	for _, id := range ids {
		res, err := tx.ExecContext(ctx,
			`DELETE FROM feed_messages WHERE account = ? AND `+where+` AND message_id = ?`, s.account, arg, id)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		removed += n
	}
	if err := s.commit(tx, removed > 0); err != nil {
		return false, err
	}
	return removed > 0, nil
}

// Fetch returns up to limit messages after the consumer's committed
// offset. ack (the cursor of the previous answer, once processed) is
// committed first; without it the same messages come again, so a session
// that died mid-batch loses nothing (at-least-once).
func (s *Store) Fetch(ctx context.Context, consumer string, ack int64, limit int) (Batch, error) {
	return s.fetch(ctx, consumer, ack, limit, false)
}

// fetch is Fetch. With wakeOnly, a batch without a waking message comes
// back empty with its pending count, and delivers nothing.
func (s *Store) fetch(ctx context.Context, consumer string, ack int64, limit int, wakeOnly bool) (Batch, error) {
	tx, err := s.db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return Batch{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit

	var committed, delivered, lost, lostThrough int64
	row := newFilterRow()
	err = tx.QueryRowContext(ctx, `SELECT committed, delivered, lost, lost_through, `+filterColumns+` FROM feed_consumers WHERE account = ? AND name = ?`,
		s.account, consumer).Scan(append([]any{&committed, &delivered, &lost, &lostThrough}, row.dest()...)...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Batch{}, err
	}
	chats, direction := row.chats, row.direction
	filter, err := row.filter()
	if err != nil {
		return Batch{}, err
	}
	if ack > delivered {
		return Batch{}, ErrAckAhead
	}
	committed = max(committed, ack)
	if committed >= lostThrough {
		lost = 0 // acknowledged past the loss
	}

	b := Batch{Cursor: committed, Gap: lost > 0, Lost: lost, Filter: filter}
	// A loss ends a wait like a waking message.
	if wakeOnly && lost == 0 {
		// Over everything pending, not one batch: quiet messages beyond
		// the limit must not hide the one that wakes.
		var waking bool
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(MAX(`+wakes+`), 0) FROM feed_messages
			WHERE account = ? AND seq > ? AND `+inChats+` AND `+inDirection,
			row.wake, row.wakeFrom, s.account, committed, chats, chats, direction, direction).Scan(&b.Pending, &waking); err != nil {
			return Batch{}, err
		}
		if !waking {
			b.Items = []Item{}
			return b, s.saveOffsets(ctx, tx, consumer, committed, delivered, lost)
		}
		b.Pending = 0
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT seq, `+wakes+`, body FROM feed_messages WHERE account = ? AND seq > ? AND `+inChats+` AND `+inDirection+`
		ORDER BY seq LIMIT ?`,
		row.wake, row.wakeFrom, s.account, committed, chats, chats, direction, direction, limit+1)
	if err != nil {
		return Batch{}, err
	}
	for rows.Next() {
		var it Item
		var body string
		if err := rows.Scan(&it.Seq, &it.Wakes, &body); err != nil {
			rows.Close()
			return Batch{}, err
		}
		if err := json.Unmarshal([]byte(body), &it.Record); err != nil {
			rows.Close()
			return Batch{}, err
		}
		b.Items = append(b.Items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Batch{}, err
	}
	if len(b.Items) > limit {
		b.Items, b.HasMore = b.Items[:limit], true
	}
	if len(b.Items) > 0 {
		b.Cursor = b.Items[len(b.Items)-1].Seq
	}
	if lost > 0 && !b.HasMore {
		// Every row this consumer reads past committed is in this batch,
		// so the cursor can step past the lost ones: acking it clears the
		// loss even when nothing newer is buffered.
		b.Cursor = max(b.Cursor, lostThrough)
	}
	if b.Items == nil {
		b.Items = []Item{}
	}
	return b, s.saveOffsets(ctx, tx, consumer, committed, max(delivered, b.Cursor), lost)
}

// probe is what a settling wait needs to know of a consumer's pending
// messages, read without delivering them.
type probe struct {
	top    int64 // highest pending seq of its read filter, 0 if none
	waking bool  // a pending message wakes it
	gap    bool  // it has an unacknowledged loss
}

// probe reads, after acknowledging up to ack in the reading only (fetch
// saves it), what is pending for consumer. Like fetch it refuses an ack
// ahead of the delivered cursor.
func (s *Store) probe(ctx context.Context, consumer string, ack int64) (probe, error) {
	var committed, delivered, lost, lostThrough int64
	row := newFilterRow()
	err := s.db.SQL.QueryRowContext(ctx, `SELECT committed, delivered, lost, lost_through, `+filterColumns+` FROM feed_consumers WHERE account = ? AND name = ?`,
		s.account, consumer).Scan(append([]any{&committed, &delivered, &lost, &lostThrough}, row.dest()...)...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return probe{}, err
	}
	if ack > delivered {
		return probe{}, ErrAckAhead
	}
	committed = max(committed, ack)
	p := probe{gap: lost > 0 && committed < lostThrough}
	err = s.db.SQL.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(seq), 0), COALESCE(MAX(`+wakes+`), 0) FROM feed_messages
		WHERE account = ? AND seq > ? AND `+inChats+` AND `+inDirection,
		row.wake, row.wakeFrom, s.account, committed, row.chats, row.chats, row.direction, row.direction).Scan(&p.top, &p.waking)
	return p, err
}

// saveOffsets stores a consumer's offsets and loss, and commits tx.
func (s *Store) saveOffsets(ctx context.Context, tx *sql.Tx, consumer string, committed, delivered, lost int64) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO feed_consumers (account, name, committed, delivered, lost, last_read) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (account, name) DO UPDATE SET committed = excluded.committed, delivered = excluded.delivered,
			lost = excluded.lost, last_read = excluded.last_read`,
		s.account, consumer, committed, delivered, lost, s.now().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// Health is where a consumer stands, read without acknowledging or
// fetching anything.
type Health struct {
	Filter
	Cursor int64 `json:"cursor" jsonschema:"this consumer's acknowledged position; the filter applies to messages after it"`
	// The counts are never left out, so none reads as 0.
	Pending       int    `json:"pending" jsonschema:"messages waiting for the read filter: what get_new_messages without wait_seconds would return, over every batch"`
	PendingWaking int    `json:"pending_waking" jsonschema:"how many of pending the wake filter lets end a wait"`
	Lost          int64  `json:"lost" jsonschema:"messages this consumer would have read that expired before it acknowledged them; the next batch reports the same lost"`
	LastRead      string `json:"last_read,omitempty" jsonschema:"when this consumer last called get_new_messages, local time with UTC offset; left out if never"`
	DeadLetters   int    `json:"dead_letters" jsonschema:"messages of this account that could not be buffered, any chat"`
}

// health reads a consumer's health and whether it chose its chats. A
// consumer without a row answers with the defaults and is not created.
func (s *Store) health(ctx context.Context, consumer string) (Health, bool, error) {
	tx, err := s.db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return Health{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck // read only

	var committed, lost, lostThrough, lastRead int64
	var chosen bool
	row := newFilterRow()
	err = tx.QueryRowContext(ctx, `SELECT committed, lost, lost_through, last_read, chats_chosen, `+filterColumns+` FROM feed_consumers WHERE account = ? AND name = ?`,
		s.account, consumer).Scan(append([]any{&committed, &lost, &lostThrough, &lastRead, &chosen}, row.dest()...)...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Health{}, false, err
	}
	f, err := row.filter()
	if err != nil {
		return Health{}, false, err
	}
	h := Health{Filter: f, Cursor: committed}
	if committed < lostThrough {
		h.Lost = lost // as fetch: acknowledged past the loss, it is gone
	}
	if lastRead > 0 {
		h.LastRead = time.Unix(lastRead, 0).Format(time.RFC3339)
	}
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(`+wakes+`), 0) FROM feed_messages
		WHERE account = ? AND seq > ? AND `+inChats+` AND `+inDirection,
		row.wake, row.wakeFrom, s.account, committed, row.chats, row.chats, row.direction, row.direction).
		Scan(&h.Pending, &h.PendingWaking); err != nil {
		return Health{}, false, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM feed_dead_letters WHERE account = ?`, s.account).
		Scan(&h.DeadLetters); err != nil {
		return Health{}, false, err
	}
	return h, chosen, nil
}

// lostOf selects, for the feed_consumers row being updated, the rows
// about to be pruned that it would have read: past its cursor, in its
// chats and direction. It takes the account and the cutoff.
const lostOf = ` FROM feed_messages m WHERE m.account = ? AND m.date_unix < ?
	AND m.seq > feed_consumers.committed
	AND (feed_consumers.chat_ids = '' OR m.chat_id IN (SELECT value FROM json_each(feed_consumers.chat_ids)))
	AND (feed_consumers.direction = 'both' OR m.out = (feed_consumers.direction = 'out'))`

// Prune drops messages older than cutoff. First it counts, for each
// consumer, the dropped rows it would have read and had not acknowledged,
// so its next batches report the loss. The ids are not kept.
func (s *Store) Prune(ctx context.Context, cutoff time.Time) (int64, error) {
	tx, err := s.db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	at := cutoff.Unix()
	if _, err := tx.ExecContext(ctx, `
		UPDATE feed_consumers SET
			lost = lost + (SELECT COUNT(*)`+lostOf+`),
			lost_through = MAX(lost_through, (SELECT COALESCE(MAX(m.seq), 0)`+lostOf+`))
		WHERE account = ?`,
		s.account, at, s.account, at, s.account); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM feed_messages WHERE account = ? AND date_unix < ?`, s.account, at)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if err := s.commit(tx, n > 0); err != nil {
		return 0, err
	}
	return n, nil
}

// DeadLetter records a message that could not be buffered, so the loss is
// visible instead of silent.
func (s *Store) DeadLetter(ctx context.Context, chatID int64, messageID int, cause error) error {
	_, err := s.db.SQL.ExecContext(ctx,
		`INSERT INTO feed_dead_letters (account, chat_id, message_id, error, at) VALUES (?, ?, ?, ?, ?)`,
		s.account, chatID, messageID, cause.Error(), time.Now().Unix())
	return err
}
