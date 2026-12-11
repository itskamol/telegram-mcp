package tele

import (
	"context"
	"fmt"
	"reflect"
	"unicode/utf16"

	"github.com/gotd/td/tg"

	"github.com/itskamol/telegram-mcp-go/internal/storage"
)

// Draft is the unsent text in a chat's input field. Telegram keeps it in
// the cloud and shows it on every device as "Draft: …" until the user
// sends or clears it.
type Draft struct {
	Text     string
	Entities []tg.MessageEntityClass
	// ReplyTo is the message the draft replies to; 0 for none (a forum
	// topic's own first message is not a reply).
	ReplyTo int
	// Reply is the reply header as Telegram returned it (quote, story or
	// another chat's message included); SaveDraft sends it back as it is
	// when set, so keeping an old draft's reply loses nothing.
	Reply     tg.InputReplyToClass
	NoPreview bool
	// HasMedia marks a draft with an attachment, which a text-only save
	// would drop. Link preview settings (inputMediaWebPage) are not one.
	HasMedia bool
}

// Empty reports whether there is nothing in the input field.
func (d Draft) Empty() bool { return d.Text == "" && !d.HasMedia }

// GetDraft reads the draft of a chat, or of one of its forum topics when
// topicID is set (General, 1, is the chat itself). A chat without a draft
// returns an empty Draft.
func (s *Service) GetDraft(ctx context.Context, r Resolved, topicID int) (Draft, error) {
	topicID = topicTarget(topicID)
	if topicID != 0 {
		res, err := s.API.MessagesGetForumTopicsByID(ctx, &tg.MessagesGetForumTopicsByIDRequest{Peer: r.Input, Topics: []int{topicID}})
		if err != nil {
			return Draft{}, fmt.Errorf("get draft: %w", err)
		}
		for _, tc := range res.Topics {
			if t, ok := tc.(*tg.ForumTopic); ok && t.ID == topicID {
				return s.inputDraft(ctx, draftOf(t.Draft, topicID)), nil
			}
		}
		return Draft{}, fmt.Errorf("chat %d has no topic %d", r.Marked, topicID)
	}
	res, err := s.API.MessagesGetPeerDialogs(ctx, []tg.InputDialogPeerClass{&tg.InputDialogPeer{Peer: r.Input}})
	if err != nil {
		return Draft{}, fmt.Errorf("get draft: %w", err)
	}
	for _, dc := range res.Dialogs {
		if d, ok := dc.(*tg.Dialog); ok {
			return s.inputDraft(ctx, draftOf(d.Draft, 0)), nil
		}
	}
	return Draft{}, nil
}

// draftOf converts Telegram's draft; nil and draftMessageEmpty are empty.
func draftOf(dc tg.DraftMessageClass, topicID int) Draft {
	d, ok := dc.(*tg.DraftMessage)
	if !ok {
		return Draft{}
	}
	_, preview := d.Media.(*tg.InputMediaWebPage)
	out := Draft{Text: d.Message, Entities: d.Entities, Reply: d.ReplyTo, NoPreview: d.NoWebpage,
		HasMedia: d.Media != nil && !preview}
	if r, ok := d.ReplyTo.(*tg.InputReplyToMessage); ok && r.ReplyToMsgID != topicID {
		out.ReplyTo = r.ReplyToMsgID
	}
	return out
}

// inputDraft makes a read draft fit to save again: Telegram returns a
// mention of a user without a username as messageEntityMentionName, but
// takes it back only as inputMessageEntityMentionName. A mention of a user
// the peer cache does not know loses its link and keeps its text.
func (s *Service) inputDraft(ctx context.Context, d Draft) Draft {
	if len(d.Entities) == 0 {
		return d
	}
	ents := make([]tg.MessageEntityClass, 0, len(d.Entities))
	for _, e := range d.Entities {
		m, ok := e.(*tg.MessageEntityMentionName)
		if !ok {
			ents = append(ents, e)
			continue
		}
		if p, err := s.Peers.Get(ctx, storage.KindUser, m.UserID); err == nil {
			ents = append(ents, &tg.InputMessageEntityMentionName{Offset: m.Offset, Length: m.Length,
				UserID: &tg.InputUser{UserID: p.ID, AccessHash: p.AccessHash}})
		}
	}
	d.Entities = ents
	return d
}

// Shown is the draft as the tools show it: its text, or "[media]" for
// an attachment without text.
func (d Draft) Shown() string {
	if d.Text == "" && d.HasMedia {
		return "[media]"
	}
	return d.Text
}

// DraftPreview is a dialog's draft as list_chats shows it; "" for none.
func DraftPreview(dc tg.DraftMessageClass) string { return draftOf(dc, 0).Shown() }

// SaveDraft puts d into a chat's (or forum topic's) input field, replacing
// whatever was there. A draft with no text clears it. d.Reply, when set,
// is sent as it is; otherwise the reply is built from d.ReplyTo and topicID.
func (s *Service) SaveDraft(ctx context.Context, r Resolved, d Draft, topicID int) error {
	reply := d.Reply
	if reply == nil {
		reply = draftReplyTo(d.ReplyTo, topicID)
	}
	_, err := s.API.MessagesSaveDraft(ctx, &tg.MessagesSaveDraftRequest{
		Peer: r.Input, Message: d.Text, Entities: d.Entities, NoWebpage: d.NoPreview, ReplyTo: reply,
	})
	if err != nil {
		return fmt.Errorf("save draft: %w", err)
	}
	return nil
}

// draftReplyTo addresses a draft's reply and topic. Unlike a send, a topic
// draft names the topic as top_msg_id, which is how Telegram files it
// under that topic.
func draftReplyTo(replyTo, topicID int) tg.InputReplyToClass {
	topicID = topicTarget(topicID)
	switch {
	case topicID != 0 && replyTo != 0:
		return &tg.InputReplyToMessage{ReplyToMsgID: replyTo, TopMsgID: topicID}
	case topicID != 0:
		return &tg.InputReplyToMessage{ReplyToMsgID: topicID, TopMsgID: topicID}
	case replyTo != 0:
		return &tg.InputReplyToMessage{ReplyToMsgID: replyTo}
	}
	return nil
}

// AppendText joins add to the end of base on a new line, moving add's
// entities past base's text. Entity offsets count UTF-16 code units.
func AppendText(base, add Formatted) Formatted {
	if base.Text == "" {
		return add
	}
	text := base.Text + "\n"
	shift := len(utf16.Encode([]rune(text)))
	ents := append([]tg.MessageEntityClass(nil), base.Entities...)
	for _, e := range add.Entities {
		ents = append(ents, shifted(e, shift))
	}
	return Formatted{Text: text + add.Text, Entities: ents}
}

// shifted is a copy of e whose offset is moved by n. Every message entity
// type has an Offset field, but gotd gives no setter for it.
func shifted(e tg.MessageEntityClass, n int) tg.MessageEntityClass {
	v := reflect.ValueOf(e)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return e
	}
	cp := reflect.New(v.Elem().Type())
	cp.Elem().Set(v.Elem())
	f := cp.Elem().FieldByName("Offset")
	if !f.IsValid() || !f.CanSet() || f.Kind() != reflect.Int {
		return e
	}
	f.SetInt(f.Int() + int64(n))
	return cp.Interface().(tg.MessageEntityClass)
}
