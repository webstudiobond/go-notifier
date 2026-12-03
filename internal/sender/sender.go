// Package sender defines drivers for outbound notification and email delivery.
package sender

import (
	"context"
	"encoding/json"
	"net/http"
	"net/mail"
	"strings"
	"time"
)

func defaultRetryDelay(attempt int) time.Duration {
	return time.Duration(attempt+1) * 200 * time.Millisecond
}

var (
	jsonMarshal               = json.Marshal
	newHTTPRequestWithContext = http.NewRequestWithContext
	defaultMaxAttempts        = 3
	retryDelay                = defaultRetryDelay
)

// Attachment represents a file payload encoded in Base64.
type Attachment struct {
	Filename      string `json:"filename"`
	MIMEType      string `json:"mime_type,omitempty"`
	ContentBase64 string `json:"content_base64"`
}

// Message represents the canonical notification and mail payload.
type Message struct {
	Subject     string       `json:"subject"`
	BodyText    string       `json:"body_text,omitempty"`
	BodyHTML    string       `json:"body_html,omitempty"`
	ReplyTo     string       `json:"reply_to,omitempty"`
	To          []string     `json:"to"`
	CC          []string     `json:"cc,omitempty"`
	BCC         []string     `json:"bcc,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

// HasRecipients reports whether the message specifies at least one destination address across To, CC, or BCC.
func (m *Message) HasRecipients() bool {
	if m == nil {
		return false
	}
	return len(m.To) > 0 || len(m.CC) > 0 || len(m.BCC) > 0
}

// ExtractEmailAddress isolates the bare email address from an RFC 5322 address string.
func ExtractEmailAddress(raw string) string {
	sanitized := strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(raw)
	trimmed := strings.TrimSpace(sanitized)
	if trimmed == "" {
		return ""
	}
	if parsed, err := mail.ParseAddress(trimmed); err == nil && parsed.Address != "" {
		return strings.TrimSpace(parsed.Address)
	}
	return trimmed
}

// Sender defines the contract implemented by each notification channel.
type Sender interface {
	Name() string
	Send(ctx context.Context, msg *Message, sendAttachments bool) error
}
