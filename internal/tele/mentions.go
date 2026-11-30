package tele

import (
	"context"
	"strings"
	"unicode/utf16"

	"github.com/gotd/td/tg"

	"github.com/itskamol/telegram-mcp-go/internal/sanitize"
	"github.com/itskamol/telegram-mcp-go/internal/storage"
)

// Mention is a user a message mentions: by @username (ID 0 unless the
// user is known) or by a link to the user (Username empty unless known).
type Mention struct {
	ID       int64  `json:"id,omitempty"`
	Username string `json:"username,omitempty"`
}

// mentions lists the users a message's entities mention, in text order,
// each once. users are the users the response carried; the peer cache
// fills in what they lack. Entity offsets count UTF-16 code units.
func (s *Service) mentions(ctx context.Context, text string, ents []tg.MessageEntityClass, users []tg.UserClass) []Mention {
	var units []uint16
	var out []Mention
	seen := map[Mention]bool{}
	for _, e := range ents {
		var m Mention
		switch e := e.(type) {
		case *tg.MessageEntityMention:
			if units == nil {
				units = utf16.Encode([]rune(text))
			}
			if e.Offset < 0 || e.Length < 0 || e.Offset+e.Length > len(units) {
				continue
			}
			m.Username = sanitize.Name(strings.TrimPrefix(string(utf16.Decode(units[e.Offset:e.Offset+e.Length])), "@"))
			m.ID = s.userByUsername(ctx, m.Username, users)
		case *tg.MessageEntityMentionName:
			m.ID = e.UserID
			m.Username = s.usernameOf(ctx, e.UserID, users)
		default:
			continue
		}
		if (m.ID == 0 && m.Username == "") || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

// usernameOf names a user from the response or the peer cache; "" if
// neither knows one.
func (s *Service) usernameOf(ctx context.Context, id int64, users []tg.UserClass) string {
	for _, u := range users {
		if u, ok := u.(*tg.User); ok && u.ID == id {
			return sanitize.Name(u.Username)
		}
	}
	if p, err := s.Peers.Get(ctx, storage.KindUser, id); err == nil {
		return sanitize.Name(p.Username)
	}
	return ""
}

// userByUsername finds a user's id from the response or the peer cache;
// 0 if neither knows it.
func (s *Service) userByUsername(ctx context.Context, username string, users []tg.UserClass) int64 {
	if username == "" {
		return 0
	}
	for _, u := range users {
		if u, ok := u.(*tg.User); ok && strings.EqualFold(u.Username, username) {
			return u.ID
		}
	}
	if p, err := s.Peers.ByUsername(ctx, username); err == nil && p.Kind == storage.KindUser {
		return p.ID
	}
	return 0
}
