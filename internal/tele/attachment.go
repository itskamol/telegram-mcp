package tele

import (
	"strings"

	"github.com/gotd/td/tg"

	"github.com/itskamol/telegram-mcp-go/internal/sanitize"
)

// File describes a document attachment on a message, so the model can
// decide whether to download or transcribe it without another call.
type File struct {
	Name     string `json:"name,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Duration int    `json:"duration_seconds,omitempty"`
}

// Attachment is the one description of a message's attachment that both
// messages and get_media_info report.
type Attachment struct {
	// Kind is "" for none, else e.g. "photo", "document", "voice", "sticker".
	Kind string
	// File is set for documents only (not photos, polls, locations, links).
	File          *File
	Width, Height int
	StickerEmoji  string
}

// describeAttachment reads a message's media once. Stranger-controlled
// strings are sanitised like sender names.
func describeAttachment(m tg.MessageMediaClass) Attachment {
	switch m := m.(type) {
	case nil, *tg.MessageMediaEmpty:
		return Attachment{}
	case *tg.MessageMediaWebPage:
		// A link preview, not a file: get_media_info reports it as not
		// downloadable, and the name says so up front.
		return Attachment{Kind: "link_preview"}
	case *tg.MessageMediaDocument:
		d, ok := m.Document.(*tg.Document)
		if !ok {
			return Attachment{Kind: "document"}
		}
		return describeDocument(d)
	default:
		// messageMediaGeoLive -> "geolive", matching the lowercase kinds above.
		return Attachment{Kind: strings.ToLower(strings.TrimPrefix(m.TypeName(), "messageMedia"))}
	}
}

func describeDocument(d *tg.Document) Attachment {
	a := Attachment{File: &File{MimeType: sanitize.Name(d.MimeType), Size: d.Size}}
	// Attributes come in no fixed order, and video stickers and GIFs carry a
	// video attribute too: collect them all, then decide, most specific kind
	// first.
	var sticker, gif, round, video, voice, audio bool
	for _, attr := range d.Attributes {
		switch attr := attr.(type) {
		case *tg.DocumentAttributeFilename:
			a.File.Name = sanitize.Name(attr.FileName)
		case *tg.DocumentAttributeSticker:
			sticker = true
			a.StickerEmoji = sanitize.Name(attr.Alt)
		case *tg.DocumentAttributeAnimated:
			gif = true
		case *tg.DocumentAttributeImageSize:
			a.Width, a.Height = attr.W, attr.H
		case *tg.DocumentAttributeVideo:
			video, round = true, round || attr.RoundMessage
			a.Width, a.Height, a.File.Duration = attr.W, attr.H, int(attr.Duration)
		case *tg.DocumentAttributeAudio:
			audio, voice = true, voice || attr.Voice
			a.File.Duration = attr.Duration
		}
	}
	switch {
	case sticker:
		a.Kind = "sticker"
	case gif:
		a.Kind = "gif"
	case round:
		a.Kind = "video_note"
	case video:
		a.Kind = "video"
	case voice:
		a.Kind = "voice"
	case audio:
		a.Kind = "audio"
	default:
		a.Kind = "document"
	}
	return a
}
