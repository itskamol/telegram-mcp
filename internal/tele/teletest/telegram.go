// Package teletest fakes the Telegram API for tests. Telegram sits where
// the real connection does (tg.NewClient(fake)): a test scripts users,
// chats and messages, runs the code under test, and checks the answers and
// the requests the fake recorded.
package teletest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// Telegram is a scripted account: the logged-in user, the users and chats
// it knows, and the messages in them. Every request is recorded, and the
// answers come from the script, so a send shows up in a later history.
// It answers what the tools use; any other request fails with an error
// naming its type, which is where a test that needs it extends the fake.
//
// Message ids follow Telegram: a channel (or supergroup) numbers its own
// messages, while private chats and basic groups share one numbering per
// account.
type Telegram struct {
	mu       sync.Mutex
	self     *tg.User
	users    []*tg.User
	chats    []tg.ChatClass // *tg.Chat and *tg.Channel
	msgs     []*tg.Message
	requests []bin.Encoder
	fail     map[uint32]error
	stall    map[uint32]bool
	parts    map[int64]map[int][]byte    // uploaded file id -> part -> bytes
	byRandom map[int64]*tg.Message       // sendMedia random id -> the message it posted
	drafts   map[string]*tg.DraftMessage // draftKey -> the chat's or topic's draft
}

// New returns a fake account logged in as self.
func New(self *tg.User) *Telegram {
	return &Telegram{self: self, users: []*tg.User{self}, fail: map[uint32]error{}, stall: map[uint32]bool{},
		parts: map[int64]map[int][]byte{}, byRandom: map[int64]*tg.Message{},
		drafts: map[string]*tg.DraftMessage{}}
}

// Self is the logged-in user.
func (f *Telegram) Self() *tg.User { return f.self }

// AddUser scripts a user the account knows.
func (f *Telegram) AddUser(u *tg.User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users = append(f.users, u)
}

// AddChat scripts a basic group (*tg.Chat) or a channel or supergroup
// (*tg.Channel) the account is in. A missing photo is filled in, since
// Telegram always sends one.
func (f *Telegram) AddChat(c tg.ChatClass) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch c := c.(type) {
	case *tg.Chat:
		if c.Photo == nil {
			c.Photo = &tg.ChatPhotoEmpty{}
		}
	case *tg.Channel:
		if c.Photo == nil {
			c.Photo = &tg.ChatPhotoEmpty{}
		}
	}
	f.chats = append(f.chats, c)
}

// AddMessage scripts a message; its PeerID says which chat it is in.
func (f *Telegram) AddMessage(m *tg.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, m)
}

// Fail makes every request of the given type (e.g.
// tg.MessagesEditMessageRequestTypeID) fail with err; nil answers again.
func (f *Telegram) Fail(typeID uint32, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.fail, typeID)
		return
	}
	f.fail[typeID] = err
}

// Stall makes every request of the given type go unanswered until its
// context ends, as when Telegram does not answer; false answers again.
func (f *Telegram) Stall(typeID uint32, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stall[typeID] = on
}

// Requests returns every request so far, oldest first.
func (f *Telegram) Requests() []bin.Encoder {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Recorded returns the requests of type T so far, oldest first, e.g.
// Recorded[*tg.MessagesSendMessageRequest](f) for the sends.
func Recorded[T bin.Encoder](f *Telegram) []T {
	var out []T
	for _, r := range f.Requests() {
		if r, ok := r.(T); ok {
			out = append(out, r)
		}
	}
	return out
}

// Uploaded returns the bytes uploaded under a file id, parts in order. The
// recorded part requests may share a buffer the uploader reuses, so read
// uploaded content here.
func (f *Telegram) Uploaded(fileID int64) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return joinParts(f.parts[fileID])
}

func joinParts(parts map[int][]byte) []byte {
	var out []byte
	for i := 0; i < len(parts); i++ {
		out = append(out, parts[i]...)
	}
	return out
}

// Invoke implements tg.Invoker.
func (f *Telegram) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, in)
	if t, ok := in.(interface{ TypeID() uint32 }); ok {
		if f.stall[t.TypeID()] {
			f.mu.Unlock() // other requests and Requests go on meanwhile
			<-ctx.Done()
			f.mu.Lock()
			return ctx.Err()
		}
		if f.fail[t.TypeID()] != nil {
			return f.fail[t.TypeID()]
		}
	}
	reply, err := f.answer(in)
	if err != nil {
		return err
	}
	// Through the wire format, so flag-dependent fields decode as they
	// would from Telegram.
	var b bin.Buffer
	if err := reply.Encode(&b); err != nil {
		return err
	}
	return out.Decode(&b)
}

func (f *Telegram) answer(in bin.Encoder) (bin.Encoder, error) {
	switch req := in.(type) {
	case *tg.MessagesGetDialogsRequest:
		return f.dialogs(), nil
	case *tg.MessagesGetHistoryRequest:
		p, err := f.peer(req.Peer)
		if err != nil {
			return nil, err
		}
		return f.history(p, req.OffsetID, req.Limit), nil
	case *tg.MessagesGetMessagesRequest:
		return f.byID(nil, req.ID), nil
	case *tg.ChannelsGetMessagesRequest:
		p, err := f.channel(req.Channel)
		if err != nil {
			return nil, err
		}
		return f.byID(p, req.ID), nil
	case *tg.MessagesSendMessageRequest:
		p, err := f.peer(req.Peer)
		if err != nil {
			return nil, err
		}
		m := f.post(p, &tg.Message{Message: req.Message, Entities: req.Entities, ReplyTo: replyHeader(req.ReplyTo)})
		return f.sent(m, req.RandomID), nil
	case *tg.MessagesForwardMessagesRequest:
		return f.forward(req)
	case *tg.MessagesReadHistoryRequest:
		if _, err := f.peer(req.Peer); err != nil {
			return nil, err
		}
		return &tg.MessagesAffectedMessages{}, nil
	case *tg.ChannelsReadHistoryRequest:
		if _, err := f.channel(req.Channel); err != nil {
			return nil, err
		}
		return &tg.BoolTrue{}, nil
	case *tg.UploadSaveFilePartRequest:
		f.savePart(req.FileID, req.FilePart, req.Bytes)
		return &tg.BoolTrue{}, nil
	case *tg.UploadSaveBigFilePartRequest:
		f.savePart(req.FileID, req.FilePart, req.Bytes)
		return &tg.BoolTrue{}, nil
	case *tg.MessagesSendMediaRequest:
		p, err := f.peer(req.Peer)
		if err != nil {
			return nil, err
		}
		// Like Telegram, a repeated random id gets the message it already sent.
		if m, ok := f.byRandom[req.RandomID]; ok {
			return f.sent(m, req.RandomID), nil
		}
		media, err := f.uploadedMedia(req.Media)
		if err != nil {
			return nil, err
		}
		m := f.post(p, &tg.Message{Message: req.Message, Entities: req.Entities, Media: media, ReplyTo: replyHeader(req.ReplyTo)})
		f.byRandom[req.RandomID] = m
		return f.sent(m, req.RandomID), nil
	case *tg.MessagesSaveDraftRequest:
		p, err := f.peer(req.Peer)
		if err != nil {
			return nil, err
		}
		topic := 0
		if r, ok := req.ReplyTo.(*tg.InputReplyToMessage); ok {
			topic = r.TopMsgID
		}
		if req.Message == "" && req.Media == nil {
			delete(f.drafts, draftKey(p, topic)) // Telegram clears a draft saved empty
			return &tg.BoolTrue{}, nil
		}
		f.drafts[draftKey(p, topic)] = &tg.DraftMessage{Message: req.Message, Entities: req.Entities,
			NoWebpage: req.NoWebpage, ReplyTo: req.ReplyTo, Date: 1_700_000_000}
		return &tg.BoolTrue{}, nil
	case *tg.MessagesGetPeerDialogsRequest:
		res := &tg.MessagesPeerDialogs{Users: f.userClasses(), Chats: slices.Clone(f.chats), State: tg.UpdatesState{}}
		for _, dp := range req.Peers {
			in, ok := dp.(*tg.InputDialogPeer)
			if !ok {
				return nil, fmt.Errorf("teletest: dialog peer %T", dp)
			}
			p, err := f.peer(in.Peer)
			if err != nil {
				return nil, err
			}
			d := &tg.Dialog{Peer: p}
			if dm, ok := f.drafts[draftKey(p, 0)]; ok {
				d.Draft = dm
			}
			res.Dialogs = append(res.Dialogs, d)
		}
		return res, nil
	case *tg.MessagesGetForumTopicsByIDRequest:
		p, err := f.peer(req.Peer)
		if err != nil {
			return nil, err
		}
		res := &tg.MessagesForumTopics{Users: f.userClasses(), Chats: slices.Clone(f.chats)}
		for _, id := range req.Topics {
			t := &tg.ForumTopic{ID: id, Title: fmt.Sprintf("topic %d", id), Peer: p, FromID: &tg.PeerUser{UserID: f.self.ID}}
			if dm, ok := f.drafts[draftKey(p, id)]; ok {
				t.Draft = dm
			}
			res.Topics = append(res.Topics, t)
		}
		res.Count = len(res.Topics)
		return res, nil
	}
	return nil, fmt.Errorf("teletest: no answer scripted for %T", in)
}

// SetDraft scripts the draft in a chat's input field, or in a forum
// topic's when topicID is set.
func (f *Telegram) SetDraft(p tg.PeerClass, topicID int, d *tg.DraftMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drafts[draftKey(p, topicID)] = d
}

// Draft is the draft now in a chat's (or topic's) input field; nil for none.
func (f *Telegram) Draft(p tg.PeerClass, topicID int) *tg.DraftMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.drafts[draftKey(p, topicID)]
}

func draftKey(p tg.PeerClass, topicID int) string { return fmt.Sprintf("%v/%d", p, topicID) }

// peer turns a request's peer into the peer messages carry, checking it
// is one the script knows.
func (f *Telegram) peer(in tg.InputPeerClass) (tg.PeerClass, error) {
	switch p := in.(type) {
	case *tg.InputPeerSelf:
		return &tg.PeerUser{UserID: f.self.ID}, nil
	case *tg.InputPeerUser:
		for _, u := range f.users {
			if u.ID == p.UserID && u.AccessHash == p.AccessHash {
				return &tg.PeerUser{UserID: u.ID}, nil
			}
		}
	case *tg.InputPeerChat:
		for _, c := range f.chats {
			if c, ok := c.(*tg.Chat); ok && c.ID == p.ChatID {
				return &tg.PeerChat{ChatID: c.ID}, nil
			}
		}
	case *tg.InputPeerChannel:
		for _, c := range f.chats {
			if c, ok := c.(*tg.Channel); ok && c.ID == p.ChannelID {
				if c.AccessHash != p.AccessHash {
					return nil, tgerr.New(400, "CHANNEL_INVALID")
				}
				return &tg.PeerChannel{ChannelID: c.ID}, nil
			}
		}
	}
	return nil, tgerr.New(400, "PEER_ID_INVALID")
}

// channel is peer for the channel form channels.* requests use.
func (f *Telegram) channel(in tg.InputChannelClass) (tg.PeerClass, error) {
	ch, ok := in.(*tg.InputChannel)
	if !ok {
		return nil, tgerr.New(400, "CHANNEL_INVALID")
	}
	return f.peer(&tg.InputPeerChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash})
}

func samePeer(a, b tg.PeerClass) bool {
	switch a := a.(type) {
	case *tg.PeerUser:
		b, ok := b.(*tg.PeerUser)
		return ok && a.UserID == b.UserID
	case *tg.PeerChat:
		b, ok := b.(*tg.PeerChat)
		return ok && a.ChatID == b.ChatID
	case *tg.PeerChannel:
		b, ok := b.(*tg.PeerChannel)
		return ok && a.ChannelID == b.ChannelID
	}
	return false
}

func isChannel(p tg.PeerClass) bool {
	_, ok := p.(*tg.PeerChannel)
	return ok
}

// sameIDSpace tells whether message ids in p and q count together.
func sameIDSpace(p, q tg.PeerClass) bool {
	if isChannel(p) || isChannel(q) {
		return samePeer(p, q)
	}
	return true
}

// messages wraps messages with every scripted user and chat.
func (f *Telegram) messages(msgs []tg.MessageClass) *tg.MessagesMessages {
	return &tg.MessagesMessages{Messages: msgs, Users: f.userClasses(), Chats: slices.Clone(f.chats)}
}

func (f *Telegram) userClasses() []tg.UserClass {
	out := make([]tg.UserClass, len(f.users))
	for i, u := range f.users {
		out[i] = u
	}
	return out
}

// dialogs lists every scripted chat and user other than self, with the
// drafts scripted for them.
func (f *Telegram) dialogs() *tg.MessagesDialogs {
	res := &tg.MessagesDialogs{Users: f.userClasses(), Chats: slices.Clone(f.chats)}
	add := func(p tg.PeerClass) {
		d := &tg.Dialog{Peer: p}
		if dm, ok := f.drafts[draftKey(p, 0)]; ok {
			d.Draft = dm
		}
		res.Dialogs = append(res.Dialogs, d)
	}
	for _, c := range f.chats {
		switch c := c.(type) {
		case *tg.Chat:
			add(&tg.PeerChat{ChatID: c.ID})
		case *tg.Channel:
			add(&tg.PeerChannel{ChannelID: c.ID})
		}
	}
	for _, u := range f.users {
		if u.ID != f.self.ID {
			add(&tg.PeerUser{UserID: u.ID})
		}
	}
	return res
}

// history is p's messages older than offsetID (0: from the newest), newest
// first, at most limit.
func (f *Telegram) history(p tg.PeerClass, offsetID, limit int) *tg.MessagesMessages {
	var in []*tg.Message
	for _, m := range f.msgs {
		if samePeer(m.PeerID, p) && (offsetID == 0 || m.ID < offsetID) {
			in = append(in, m)
		}
	}
	slices.SortFunc(in, func(a, b *tg.Message) int { return b.ID - a.ID })
	if limit > 0 && len(in) > limit {
		in = in[:limit]
	}
	out := make([]tg.MessageClass, len(in))
	for i, m := range in {
		out[i] = m
	}
	return f.messages(out)
}

// byID answers messages by id: in channel p, or in the account's shared
// numbering when p is nil. Unknown ids come back as messageEmpty.
func (f *Telegram) byID(p tg.PeerClass, ids []tg.InputMessageClass) *tg.MessagesMessages {
	var out []tg.MessageClass
	for _, im := range ids {
		id := 0
		if im, ok := im.(*tg.InputMessageID); ok {
			id = im.ID
		}
		out = append(out, &tg.MessageEmpty{ID: id})
		for _, m := range f.msgs {
			if m.ID == id && (p == nil && !isChannel(m.PeerID) || p != nil && samePeer(m.PeerID, p)) {
				out[len(out)-1] = m
				break
			}
		}
	}
	return f.messages(out)
}

// post stores m as a new message of self in p, with the next free id.
func (f *Telegram) post(p tg.PeerClass, m *tg.Message) *tg.Message {
	m.ID = 1
	for _, x := range f.msgs {
		if sameIDSpace(x.PeerID, p) {
			m.ID = max(m.ID, x.ID+1)
		}
	}
	m.PeerID, m.Out, m.Date = p, true, int(time.Now().Unix())
	if !isChannel(p) || !f.isBroadcast(p) {
		m.FromID = &tg.PeerUser{UserID: f.self.ID}
	}
	f.msgs = append(f.msgs, m)
	return m
}

func (f *Telegram) isBroadcast(p tg.PeerClass) bool {
	for _, c := range f.chats {
		if c, ok := c.(*tg.Channel); ok && samePeer(p, &tg.PeerChannel{ChannelID: c.ID}) {
			return c.Broadcast
		}
	}
	return false
}

// sent is Telegram's answer to a send: the new id for the random id.
func (f *Telegram) sent(m *tg.Message, randomID int64) *tg.Updates {
	return &tg.Updates{
		Updates: []tg.UpdateClass{&tg.UpdateMessageID{ID: m.ID, RandomID: randomID}, newMessage(m)},
		Users:   f.userClasses(), Chats: slices.Clone(f.chats), Date: m.Date,
	}
}

// forward copies messages of FromPeer into ToPeer, marked as forwarded,
// and answers one new id per random id.
func (f *Telegram) forward(req *tg.MessagesForwardMessagesRequest) (bin.Encoder, error) {
	from, err := f.peer(req.FromPeer)
	if err != nil {
		return nil, err
	}
	to, err := f.peer(req.ToPeer)
	if err != nil {
		return nil, err
	}
	if len(req.RandomID) != len(req.ID) {
		return nil, tgerr.New(400, "RANDOM_ID_INVALID")
	}
	var orig []*tg.Message
	for _, id := range req.ID {
		i := slices.IndexFunc(f.msgs, func(m *tg.Message) bool { return m.ID == id && samePeer(m.PeerID, from) })
		if i < 0 {
			return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
		}
		orig = append(orig, f.msgs[i])
	}
	upd := &tg.Updates{Users: f.userClasses(), Chats: slices.Clone(f.chats), Date: int(time.Now().Unix())}
	for i, o := range orig {
		source := o.FromID
		if source == nil {
			source = o.PeerID
		}
		var reply tg.MessageReplyHeaderClass
		if req.TopMsgID != 0 {
			reply = &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: req.TopMsgID}
		}
		m := f.post(to, &tg.Message{Message: o.Message, Entities: o.Entities, Media: o.Media, ReplyTo: reply,
			FwdFrom: tg.MessageFwdHeader{FromID: source, Date: o.Date}})
		upd.Updates = append(upd.Updates, &tg.UpdateMessageID{ID: m.ID, RandomID: req.RandomID[i]}, newMessage(m))
	}
	return upd, nil
}

// savePart keeps a copy: the uploader may reuse its buffer.
func (f *Telegram) savePart(fileID int64, part int, b []byte) {
	if f.parts[fileID] == nil {
		f.parts[fileID] = map[int][]byte{}
	}
	f.parts[fileID][part] = slices.Clone(b)
}

// uploadedMedia is the media a message gets for an uploaded file, which
// must have been uploaded in full first.
func (f *Telegram) uploadedMedia(in tg.InputMediaClass) (tg.MessageMediaClass, error) {
	var file tg.InputFileClass
	switch in := in.(type) {
	case *tg.InputMediaUploadedPhoto:
		file = in.File
	case *tg.InputMediaUploadedDocument:
		file = in.File
	default:
		return nil, fmt.Errorf("teletest: no answer scripted for media %T", in)
	}
	var id int64
	var parts int
	switch file := file.(type) {
	case *tg.InputFile:
		id, parts = file.ID, file.Parts
	case *tg.InputFileBig:
		id, parts = file.ID, file.Parts
	}
	got := f.parts[id]
	for i := 0; i < parts; i++ {
		if _, ok := got[i]; !ok {
			return nil, tgerr.New(400, "FILE_PARTS_INVALID")
		}
	}
	size := int64(len(joinParts(got)))
	if in, ok := in.(*tg.InputMediaUploadedDocument); ok {
		return &tg.MessageMediaDocument{Document: &tg.Document{ID: id, MimeType: in.MimeType, Size: size,
			Attributes: in.Attributes}}, nil
	}
	return &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: id, Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "x", Size: int(size)}}}}, nil
}

func newMessage(m *tg.Message) tg.UpdateClass {
	if isChannel(m.PeerID) {
		return &tg.UpdateNewChannelMessage{Message: m}
	}
	return &tg.UpdateNewMessage{Message: m}
}

// replyHeader is the header a message sent with reply_to carries.
func replyHeader(r tg.InputReplyToClass) tg.MessageReplyHeaderClass {
	in, ok := r.(*tg.InputReplyToMessage)
	if !ok {
		return nil
	}
	h := &tg.MessageReplyHeader{ReplyToMsgID: in.ReplyToMsgID}
	if in.TopMsgID != 0 {
		h.ForumTopic, h.ReplyToTopID = true, in.TopMsgID
	}
	return h
}
