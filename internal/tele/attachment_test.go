package tele

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/itskamol/telegram-mcp-go/internal/storage"
)

func docMedia(mimeType string, size int64, attrs ...tg.DocumentAttributeClass) tg.MessageMediaClass {
	return &tg.MessageMediaDocument{Document: &tg.Document{ID: 1, MimeType: mimeType, Size: size, Attributes: attrs}}
}

// One description per attachment kind. Telegram lists a document's
// attributes in no fixed order, and several kinds carry a video attribute:
// the kind must not depend on which comes first (seen live: a video sticker
// came back as "video").
func TestDescribeAttachment(t *testing.T) {
	name := &tg.DocumentAttributeFilename{FileName: "x"}
	cases := map[string]struct {
		media tg.MessageMediaClass
		want  Attachment
	}{
		"none":         {nil, Attachment{}},
		"empty":        {&tg.MessageMediaEmpty{}, Attachment{}},
		"photo":        {&tg.MessageMediaPhoto{}, Attachment{Kind: "photo"}},
		"link preview": {&tg.MessageMediaWebPage{}, Attachment{Kind: "link_preview"}},
		"geolive":      {&tg.MessageMediaGeoLive{}, Attachment{Kind: "geolive"}},
		"expired document": {&tg.MessageMediaDocument{Document: &tg.DocumentEmpty{}},
			Attachment{Kind: "document"}},
		"document": {docMedia("application/pdf", 12345, &tg.DocumentAttributeFilename{FileName: "report.pdf"}),
			Attachment{Kind: "document", File: &File{Name: "report.pdf", MimeType: "application/pdf", Size: 12345}}},
		"file name sanitised": {docMedia("text/plain", 3, &tg.DocumentAttributeFilename{FileName: "a\u202Eb\nc.txt"}),
			Attachment{Kind: "document", File: &File{Name: "ab c.txt", MimeType: "text/plain", Size: 3}}},
		"voice": {docMedia("audio/ogg", 900, &tg.DocumentAttributeAudio{Voice: true, Duration: 7}),
			Attachment{Kind: "voice", File: &File{MimeType: "audio/ogg", Size: 900, Duration: 7}}},
		"music": {docMedia("audio/mpeg", 5000, name, &tg.DocumentAttributeAudio{Duration: 180}),
			Attachment{Kind: "audio", File: &File{Name: "x", MimeType: "audio/mpeg", Size: 5000, Duration: 180}}},
		"round video": {docMedia("video/mp4", 800, &tg.DocumentAttributeVideo{RoundMessage: true, W: 384, H: 384, Duration: 12.6}),
			Attachment{Kind: "video_note", File: &File{MimeType: "video/mp4", Size: 800, Duration: 12}, Width: 384, Height: 384}},
		"video": {docMedia("video/mp4", 4000, &tg.DocumentAttributeVideo{W: 1280, H: 720, Duration: 61}, name),
			Attachment{Kind: "video", File: &File{Name: "x", MimeType: "video/mp4", Size: 4000, Duration: 61}, Width: 1280, Height: 720}},
		"video sticker": {docMedia("video/webm", 10, &tg.DocumentAttributeVideo{W: 512, H: 512, Duration: 3}, name, &tg.DocumentAttributeSticker{Alt: "🤝"}),
			Attachment{Kind: "sticker", File: &File{Name: "x", MimeType: "video/webm", Size: 10, Duration: 3}, Width: 512, Height: 512, StickerEmoji: "🤝"}},
		"animated sticker": {docMedia("application/x-tgsticker", 20, &tg.DocumentAttributeImageSize{W: 512, H: 512}, &tg.DocumentAttributeSticker{Alt: "😂"}, name),
			Attachment{Kind: "sticker", File: &File{Name: "x", MimeType: "application/x-tgsticker", Size: 20}, Width: 512, Height: 512, StickerEmoji: "😂"}},
		"gif": {docMedia("video/mp4", 30, &tg.DocumentAttributeVideo{W: 422, H: 280, Duration: 2}, &tg.DocumentAttributeAnimated{}, name),
			Attachment{Kind: "gif", File: &File{Name: "x", MimeType: "video/mp4", Size: 30, Duration: 2}, Width: 422, Height: 280}},
	}
	for n, c := range cases {
		if got := describeAttachment(c.media); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v %+v\nwant %+v %+v", n, got, got.File, c.want, c.want.File)
		}
	}
}

func convertMedia(t *testing.T, media tg.MessageMediaClass) Message {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := &Service{Peers: storage.NewPeers(db, "default"), SelfID: 1}
	msg := &tg.Message{ID: 3, PeerID: &tg.PeerUser{UserID: 1}, Out: true, Message: "hi", Media: media}
	m, ok, err := s.Convert(context.Background(), msg, tg.Entities{})
	if err != nil || !ok {
		t.Fatalf("convert: %v %v", ok, err)
	}
	return m
}

func TestMessageCarriesFile(t *testing.T) {
	doc := convertMedia(t, docMedia("application/pdf", 12345, &tg.DocumentAttributeFilename{FileName: "report.pdf"}))
	if doc.Media != "document" || doc.File == nil || *doc.File != (File{Name: "report.pdf", MimeType: "application/pdf", Size: 12345}) {
		t.Errorf("document: %q %+v", doc.Media, doc.File)
	}
	voice := convertMedia(t, docMedia("audio/ogg", 900, &tg.DocumentAttributeAudio{Voice: true, Duration: 7}))
	if voice.Media != "voice" || voice.File == nil || voice.File.Duration != 7 {
		t.Errorf("voice: %q %+v", voice.Media, voice.File)
	}
	if m := convertMedia(t, &tg.MessageMediaPhoto{}); m.Media != "photo" || m.File != nil {
		t.Errorf("photo: %q %+v", m.Media, m.File)
	}
	if m := convertMedia(t, nil); m.Media != "" || m.File != nil {
		t.Errorf("text: %q %+v", m.Media, m.File)
	}
}

// get_media_info and the message read one description, so they agree.
func TestMediaInfoAgreesWithMessage(t *testing.T) {
	media := docMedia("audio/ogg", 900, &tg.DocumentAttributeFilename{FileName: "note\u200B.ogg"},
		&tg.DocumentAttributeAudio{Voice: true, Duration: 7})
	m := convertMedia(t, media)
	f, err := mediaFile(Resolved{Marked: 1}, 3, media)
	if err != nil {
		t.Fatal(err)
	}
	got := File{Name: f.Info.FileName, MimeType: f.Info.MimeType, Size: f.Info.Size, Duration: f.Info.Duration}
	if m.File == nil || got != *m.File || f.Info.Kind != m.Media || !f.Info.Downloadable {
		t.Errorf("media info %+v, message %q %+v", f.Info, m.Media, m.File)
	}
	if got.Name != "note.ogg" {
		t.Errorf("name %q not sanitised", got.Name)
	}
}
