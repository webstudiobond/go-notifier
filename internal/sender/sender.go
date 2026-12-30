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

var addressSanitizer = strings.NewReplacer("\r", "", "\n", "", "\x00", "")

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
	return hasAddress(m.To) || hasAddress(m.CC) || hasAddress(m.BCC)
}

// UniqueRecipients returns distinct extracted addresses across To, CC, and BCC, preserving first casing and order.
func (m *Message) UniqueRecipients() []string {
	if m == nil {
		return nil
	}
	total := len(m.To) + len(m.CC) + len(m.BCC)
	if total == 0 {
		return nil
	}

	seen := make(map[string]struct{}, total)
	recipients := make([]string, 0, total)
	for _, list := range [][]string{m.To, m.CC, m.BCC} {
		for _, raw := range list {
			addr := ExtractEmailAddress(raw)
			if addr == "" {
				continue
			}
			key := strings.ToLower(addr)
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			recipients = append(recipients, addr)
		}
	}
	return recipients
}

func hasAddress(list []string) bool {
	for _, raw := range list {
		if ExtractEmailAddress(raw) != "" {
			return true
		}
	}
	return false
}

// ExtractEmailAddress isolates the bare email address from an RFC 5322 address string.
func ExtractEmailAddress(raw string) string {
	trimmed := strings.TrimSpace(addressSanitizer.Replace(raw))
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
