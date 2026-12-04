package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itskamol/telegram-mcp-go/internal/feed"
)

// Feed gives get_new_messages its buffer; nil when no chat is watched.
type Feed struct {
	Store     *feed.Store     // delete_messages drops what it deleted
	Consumers *feed.Consumers // the readers of Store
}

var consumerRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

type newMessagesIn struct {
	Consumer      string `json:"consumer,omitempty" jsonschema:"name of this reader, kept by the server across sessions; default \"default\". Use one name per task, e.g. daily-digest"`
	AckCursor     int64  `json:"ack_cursor,omitempty" jsonschema:"cursor from the previous answer, once those messages are handled: acknowledges every message up to and including it, not the ones this call returns. Omit it and the same messages come again"`
	Limit         int    `json:"limit,omitempty" jsonschema:"max messages, default 50, max 100"`
	WaitSeconds   int    `json:"wait_seconds,omitempty" jsonschema:"if nothing is new, wait up to this many seconds (max 45) for a message instead of answering empty"`
	SettleSeconds int    `json:"settle_seconds,omitempty" jsonschema:"with wait_seconds only: after the first waking message, keep collecting until no new message has arrived for this many seconds, so a burst comes as one batch; capped by wait_seconds. Refused without wait_seconds"`
}

// CheckConsumer checks a consumer name as get_new_messages does.
func CheckConsumer(name string) error {
	_, err := consumerName(name)
	return err
}

// consumerName applies the default name and checks it.
func consumerName(name string) (string, error) {
	if name == "" {
		return "default", nil
	}
	if !consumerRe.MatchString(name) {
		return "", errors.New("consumer must be 1-64 letters, digits, '.', '_' or '-'")
	}
	return name, nil
}

func (s *Server) getNewMessages(ctx context.Context, _ *mcp.CallToolRequest, in newMessagesIn) (*mcp.CallToolResult, feed.Batch, error) {
	consumer, err := consumerName(in.Consumer)
	if err != nil {
		return nil, feed.Batch{}, err
	}
	b, err := s.feed.Consumers.Next(ctx, consumer, feed.Request{
		Ack:    in.AckCursor,
		Limit:  in.Limit,
		Wait:   time.Duration(in.WaitSeconds) * time.Second,
		Settle: time.Duration(in.SettleSeconds) * time.Second,
	})
	return nil, b, err
}

type feedFilterIn struct {
	Consumer string `json:"consumer,omitempty" jsonschema:"consumer to set, as named in get_new_messages; default \"default\""`
	// A pointer: an empty list (back to all chats) differs from no list.
	ChatIDs   *[]ChatRef `json:"chat_ids,omitempty" jsonschema:"read only these chats; [] reads every watched chat again; omit to keep the current list. Only chats the user set to be watched in config.toml can be chosen"`
	Direction string     `json:"direction,omitempty" jsonschema:"in (messages to this account; in Saved Messages Telegram marks none as out, so every message there is in), out (its own messages) or both; omit to keep the current one"`
	Wake      string     `json:"wake,omitempty" jsonschema:"what ends a get_new_messages wait: all (default, every message read) or addressed (mentions_me, reply_to_me, or any incoming private-chat message, Saved Messages included). It never hides a message from a read; omit to keep the current one"`
	WakeFrom  *[]int64   `json:"wake_from,omitempty" jsonschema:"sender ids (from_id) whose messages always end a wait; [] clears the list; omit to keep it"`
}

type feedFilterOut struct {
	Consumer string `json:"consumer"`
	feed.Health
}

func (s *Server) setFeedFilter(ctx context.Context, _ *mcp.CallToolRequest, in feedFilterIn) (*mcp.CallToolResult, feedFilterOut, error) {
	consumer, err := consumerName(in.Consumer)
	if err != nil {
		return nil, feedFilterOut{}, err
	}
	// With only a name this is a health read: it must not create the
	// consumer, which a later prune would then charge with losses.
	if in.ChatIDs != nil || in.Direction != "" || in.Wake != "" || in.WakeFrom != nil {
		if _, _, err := s.setFilter(ctx, consumer, in); err != nil {
			return nil, feedFilterOut{}, err
		}
	}
	h, err := s.feed.Consumers.Health(ctx, consumer)
	if err != nil {
		return nil, feedFilterOut{}, err
	}
	return nil, feedFilterOut{Consumer: consumer, Health: h}, nil
}

// setFilter checks and stores a consumer's filter; omitted parts keep
// their value. The direction and wake are checked first, so a bad one
// fails before any chat is resolved through Telegram.
func (s *Server) setFilter(ctx context.Context, consumer string, in feedFilterIn) (feed.Filter, int64, error) {
	if err := feed.CheckDirection(in.Direction); err != nil {
		return feed.Filter{}, 0, err
	}
	if err := feed.CheckWake(in.Wake); err != nil {
		return feed.Filter{}, 0, err
	}
	change := feed.FilterChange{Direction: in.Direction, Wake: in.Wake, WakeFrom: in.WakeFrom}
	if in.ChatIDs != nil {
		ids, err := s.feedChats(ctx, *in.ChatIDs)
		if err != nil {
			return feed.Filter{}, 0, err
		}
		change.Chats = &ids
	}
	return s.feed.Consumers.SetFilter(ctx, consumer, change)
}

// feedChats resolves a chat filter. It can only narrow what the user set
// to be buffered: a chat outside it would just never get messages, which
// an agent would read as a quiet chat.
func (s *Server) feedChats(ctx context.Context, refs []ChatRef) ([]int64, error) {
	chats := make([]int64, 0, len(refs))
	for _, ref := range refs {
		r, err := s.chat(ctx, ref)
		if err != nil {
			return nil, err
		}
		if !s.feed.Consumers.Scope().Has(r.Marked) {
			return nil, fmt.Errorf("chat %d is not watched; ask the user to add it to watch_chat_ids in config.toml", r.Marked)
		}
		chats = append(chats, r.Marked)
	}
	return chats, nil
}
