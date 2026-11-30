package feed

import (
	"context"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"

	"github.com/itskamol/telegram-mcp-go/internal/sanitize"
	"github.com/itskamol/telegram-mcp-go/internal/storage"
	"github.com/itskamol/telegram-mcp-go/internal/tele"
)

// Record is a buffered message: the shared message plus what only the
// feed knows, because it needs the buffer or the account's own id.
type Record struct {
	tele.Message
	// MentionsMe and ReplyToMe are never left out, so an agent's rule for
	// answering is one check.
	MentionsMe  bool           `json:"mentions_me" jsonschema:"Telegram marks the message as mentioning this account, or it names the account's id or username"`
	ReplyToMe   bool           `json:"reply_to_me" jsonschema:"the replied-to message was sent by this account"`
	AddressedTo []tele.Mention `json:"addressed_to,omitempty" jsonschema:"users mentioned plus the author of the replied-to message; in a private chat every incoming message lists this account"`
	Reply       *Reply         `json:"reply,omitempty" jsonschema:"the replied-to message; only its id when neither the buffer nor Telegram could give it"`
	// PreviousText is set only on an edit whose earlier version is still
	// in the buffer; no diff is computed.
	PreviousText string `json:"previous_text,omitempty" jsonschema:"on an edit, the first 500 characters of the text before it, when the earlier version was buffered"`
}

// Reply is what a reply's target says, from the buffer or fetched.
type Reply struct {
	ID       int    `json:"id"`
	FromID   int64  `json:"from_id,omitempty"`
	FromName string `json:"from_name,omitempty"`
	Text     string `json:"text,omitempty" jsonschema:"first 200 characters"`
	Media    string `json:"media,omitempty"`
}

// replyTextLimit is how much of the replied-to text a reply carries, and
// previousTextLimit how much of the earlier text an edit carries.
const (
	replyTextLimit    = 200
	previousTextLimit = 500
)

// ingest builds the record of one message from a Telegram update. Finding
// the reply target is best effort: the buffer, else one bounded fetch; a
// miss or a failed lookup leaves only its id, so context never delays the
// message beyond that fetch's timeout or loses it.
func (h *Handler) ingest(ctx context.Context, m *tg.Message, kind string, e tg.Entities) (Record, bool, error) {
	x, ok, err := h.Service.Convert(ctx, m, e)
	if err != nil || !ok {
		return Record{}, ok, err
	}
	me := tele.Mention{ID: h.Service.SelfID, Username: h.Service.Me.Username}
	r := Record{Message: x, MentionsMe: m.Mentioned}
	to := addressees{}
	for _, mn := range x.Mentions {
		if mn.ID == me.ID || (me.Username != "" && strings.EqualFold(mn.Username, me.Username)) {
			r.MentionsMe = true
			mn = me
		}
		to.add(mn)
	}
	if kind == storage.KindUser && !x.Out {
		to.add(me) // a private chat is a conversation with this account
	}
	if x.ReplyTo != 0 { // a message that only points at its forum topic has none
		r.Reply = &Reply{ID: x.ReplyTo}
		if h.sameChat(m) {
			if t, found := h.replyTarget(ctx, x.ChatID, x.ReplyTo); found {
				r.Reply = replyOf(t)
				author := tele.Mention{ID: t.FromID}
				if t.Out || t.FromID == me.ID {
					r.ReplyToMe, author = true, me
				} else if p, err := h.Service.Peers.Get(ctx, storage.KindUser, t.FromID); err == nil && t.FromID > 0 {
					author.Username = sanitize.Name(p.Username)
				}
				if author.ID != 0 {
					to.add(author)
				}
			}
		}
	}
	r.AddressedTo = to.list
	if x.Edited {
		// A redelivered or older version gets its own text here, but the
		// store keeps only a newer edit, so it never lands.
		if t, found, err := h.Store.Get(ctx, x.ChatID, x.ID); err == nil && found {
			r.PreviousText = cut(t.Text, previousTextLimit)
		}
	}
	return r, true, nil
}

// sameChat tells whether a message replies inside its own chat; a reply to
// another chat's message must not be matched with a buffered id.
func (h *Handler) sameChat(m *tg.Message) bool {
	hdr, ok := m.ReplyTo.(*tg.MessageReplyHeader)
	if !ok {
		return false
	}
	p, set := hdr.GetReplyToPeerID()
	if !set {
		return true
	}
	chat, _ := tele.ChatOfPeer(p)
	own, _ := tele.ChatOfPeer(m.PeerID)
	return chat == own
}

func replyOf(t Record) *Reply {
	return &Reply{ID: t.ID, FromID: t.FromID, FromName: sanitize.Name(t.FromName),
		Text: cut(t.Text, replyTextLimit), Media: t.Media}
}

// cut keeps the first n characters of a buffered text, sanitised like
// message text.
func cut(s string, n int) string {
	text := []rune(s)
	if len(text) > n {
		text = text[:n]
	}
	return sanitize.Text(string(text))
}

// addressees collects users once each, by id or else by username.
type addressees struct {
	list []tele.Mention
	seen map[string]bool
}

func (a *addressees) add(m tele.Mention) {
	key := "@" + strings.ToLower(m.Username)
	if m.ID != 0 {
		key = strconv.FormatInt(m.ID, 10)
	}
	if a.seen == nil {
		a.seen = map[string]bool{}
	}
	if a.seen[key] {
		return
	}
	a.seen[key] = true
	m.Username = sanitize.Name(m.Username)
	a.list = append(a.list, m)
}
