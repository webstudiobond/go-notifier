package sender

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"unicode/utf16"

	"github.com/webstudiobond/go-notifier/internal/config"
)

const (
	telegramMaxUTF16        = 4000
	telegramMaxSubjectUTF16 = 256
	telegramTruncatedSuffix = "\n...(truncated)"
	telegramTitleEllipsis   = "..."
)

func defaultNewMultipartWriter(w io.Writer) *multipart.Writer {
	return multipart.NewWriter(w)
}

var (
	newMultipartWriter = defaultNewMultipartWriter
)

// TelegramSender dispatches notifications and documents to Telegram.
type TelegramSender struct {
	client   *http.Client
	name     string
	baseURL  string
	token    string
	chatID   string
	siteName string
}

type tgMessagePayload struct {
	ChatID    string `json:"chat_id"`
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode"`
}

// NewTelegramSender creates an initialized TelegramSender driver.
func NewTelegramSender(name, token, chatID, siteName string) *TelegramSender {
	return &TelegramSender{
		client:   newDefaultHTTPClient(),
		name:     normalizeSenderName(name, config.ChannelTypeTelegram),
		baseURL:  "https://api.telegram.org",
		token:    token,
		chatID:   chatID,
		siteName: siteName,
	}
}

// Name returns the driver identifier.
func (s *TelegramSender) Name() string {
	return s.name
}

// Send formats and delivers text messages and optional documents to Telegram.
func (s *TelegramSender) Send(ctx context.Context, msg *Message, sendAttachments bool) error {
	text := s.formatMessage(msg)
	if err := s.sendTextMessage(ctx, text); err != nil {
		return err
	}

	if sendAttachments && len(msg.Attachments) > 0 {
		for _, att := range msg.Attachments {
			if err := s.sendDocument(ctx, att); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *TelegramSender) endpoint(apiMethod string) string {
	return s.baseURL + "/bot" + url.PathEscape(s.token) + "/" + url.PathEscape(apiMethod)
}

func (s *TelegramSender) formatMessage(msg *Message) string {
	siteName := clipUTF16(s.siteName, telegramMaxSubjectUTF16, telegramTitleEllipsis)
	subject := clipUTF16(msg.Subject, telegramMaxSubjectUTF16, telegramTitleEllipsis)

	header := "🔔 <b>" + html.EscapeString(siteName) + "</b>\n\n<b>Subject:</b> " + html.EscapeString(subject) + "\n\n"
	content := msg.BodyText
	if content == "" {
		content = msg.BodyHTML
	}
	content = clipUTF16(content, max(telegramMaxUTF16-utf16Len(header), 0), telegramTruncatedSuffix)
	return header + html.EscapeString(content)
}

func clipUTF16(value string, maxUnits int, suffix string) string {
	if utf16Len(value) <= maxUnits {
		return value
	}
	limit := max(maxUnits-utf16Len(suffix), 0)
	return truncateUTF16(value, limit) + suffix
}

func runeUTF16Units(r rune) int {
	return max(utf16.RuneLen(r), 1)
}

func utf16Len(value string) int {
	units := 0
	for _, r := range value {
		units += runeUTF16Units(r)
	}
	return units
}

func truncateUTF16(value string, maxUnits int) string {
	if maxUnits <= 0 {
		return ""
	}
	units := 0
	for i, r := range value {
		n := runeUTF16Units(r)
		if units+n > maxUnits {
			return value[:i]
		}
		units += n
	}
	return value
}

func (s *TelegramSender) sendTextMessage(ctx context.Context, text string) error {
	endpoint := s.endpoint("sendMessage")
	payload := tgMessagePayload{
		ChatID:    s.chatID,
		Text:      text,
		ParseMode: "HTML",
	}

	raw, err := jsonMarshal(payload)
	if err != nil {
		return fmt.Errorf("marshal telegram payload: %w", err)
	}

	return executeHTTPRetry(ctx, s.client, config.ChannelTypeTelegram, func() (*http.Request, error) {
		req, err := newSanitizedRequest(ctx, http.MethodPost, endpoint, "telegram message", bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		return req, nil
	})
}

func (s *TelegramSender) sendDocument(ctx context.Context, att Attachment) error {
	data, err := base64.StdEncoding.DecodeString(att.ContentBase64)
	if err != nil {
		return fmt.Errorf("decode telegram attachment %s: %w", att.Filename, err)
	}

	var buf bytes.Buffer
	w := newMultipartWriter(&buf)

	if err = w.WriteField("chat_id", s.chatID); err != nil {
		return fmt.Errorf("write telegram chat_id field: %w", err)
	}

	part, err := w.CreateFormFile("document", att.Filename)
	if err != nil {
		return fmt.Errorf("create telegram document form file: %w", err)
	}

	if _, err = part.Write(data); err != nil {
		return fmt.Errorf("write telegram document data: %w", err)
	}

	if err = w.Close(); err != nil {
		return fmt.Errorf("close telegram multipart writer: %w", err)
	}

	endpoint := s.endpoint("sendDocument")
	contentType := w.FormDataContentType()

	return executeHTTPRetry(ctx, s.client, config.ChannelTypeTelegram, func() (*http.Request, error) {
		req, err := newSanitizedRequest(ctx, http.MethodPost, endpoint, "telegram document", bytes.NewReader(buf.Bytes()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", contentType)
		return req, nil
	})
}
