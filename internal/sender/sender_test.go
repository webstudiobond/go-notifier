package sender

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
)

func mockFastRetryDelay(_ int) time.Duration {
	return time.Millisecond
}

func init() {
	retryDelay = mockFastRetryDelay
}

type roundTripFunc func(req *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestMatrixSender_Send(t *testing.T) {
	var receivedMessage bool
	var receivedUpload bool
	var receivedFileEvent bool

	mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/_matrix/media/v3/upload"):
			receivedUpload = true
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"content_uri":"mxc://example.org/abc123"}`)),
				Header:     make(http.Header),
			}, nil
		case strings.Contains(r.URL.Path, "/send/m.room.message/"):
			var raw map[string]any
			if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
				t.Errorf("failed to decode matrix payload: %v", err)
			}
			msgType, ok := raw["msgtype"].(string)
			if !ok {
				t.Errorf("missing string msgtype in payload")
			}
			switch msgType {
			case "m.text":
				receivedMessage = true
			case "m.file":
				receivedFileEvent = true
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"event_id":"$abc"}`)),
				Header:     make(http.Header),
			}, nil
		default:
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Body:       io.NopCloser(bytes.NewReader(nil)),
				Header:     make(http.Header),
			}, nil
		}
	})

	sender := NewMatrixSender("https://matrix.example.com", "!room:example.com", "accesstoken123", "Matrix Site")
	sender.client = &http.Client{Transport: mockTransport}

	msg := &Message{
		Subject:  "Security Alert",
		BodyText: "Attack blocked",
		BodyHTML: "<b>Attack blocked</b>",
		Attachments: []Attachment{
			{
				Filename:      "sample.txt",
				MIMEType:      "text/plain",
				ContentBase64: base64.StdEncoding.EncodeToString([]byte("log data")),
			},
		},
	}

	err := sender.Send(context.Background(), msg, true)
	if err != nil {
		t.Fatalf("unexpected matrix send error: %v", err)
	}

	if !receivedMessage {
		t.Errorf("expected matrix text message to be received")
	}
	if !receivedUpload {
		t.Errorf("expected matrix media upload to be received")
	}
	if !receivedFileEvent {
		t.Errorf("expected matrix file event to be received")
	}
}

func TestNtfySender_Send(t *testing.T) {
	var receivedCount int

	mockTransport := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		receivedCount++
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"id":"123"}`)),
			Header:     make(http.Header),
		}, nil
	})

	sender := NewNtfySender("https://ntfy.example.org", "alerts", "token123", "Ntfy Site")
	sender.client = &http.Client{Transport: mockTransport}

	msg := &Message{
		Subject:  "High Contention",
		BodyText: "CPU load exceeds threshold",
		Attachments: []Attachment{
			{
				Filename:      "log.txt",
				MIMEType:      "text/plain",
				ContentBase64: base64.StdEncoding.EncodeToString([]byte("sample log content")),
			},
		},
	}

	err := sender.Send(context.Background(), msg, true)
	if err != nil {
		t.Fatalf("unexpected ntfy send error: %v", err)
	}

	if receivedCount != 2 {
		t.Errorf("expected 2 ntfy requests (text + file), got %d", receivedCount)
	}
}

func TestSMTPSender_BuildMIMEMessage(t *testing.T) {
	cfg := config.SMTPAccountConfig{
		Host:     "smtp.example.com",
		Port:     465,
		Mail:     "noreply@example.com",
		Password: "password123",
		FromName: "Support Team",
	}

	sender := NewSMTPSender(&cfg, "SMTP Site")

	msg := &Message{
		To:       []string{"recipient@example.net"},
		Subject:  "Invoice #1001",
		BodyText: "Please find your invoice attached.",
		BodyHTML: "<p>Please find your invoice attached.</p>",
		ReplyTo:  "billing@example.org",
		Attachments: []Attachment{
			{
				Filename:      "invoice.pdf",
				MIMEType:      "application/pdf",
				ContentBase64: base64.StdEncoding.EncodeToString([]byte("binary pdf content")),
			},
		},
	}

	raw := string(sender.buildMIMEMessage(msg))

	if !strings.Contains(raw, "From: Support Team <noreply@example.com>") {
		t.Errorf("expected From header, got:\n%s", raw)
	}
	if !strings.Contains(raw, "To: recipient@example.net") {
		t.Errorf("expected To header, got:\n%s", raw)
	}
	if !strings.Contains(raw, "Reply-To: billing@example.org") {
		t.Errorf("expected Reply-To header, got:\n%s", raw)
	}
	if !strings.Contains(raw, "multipart/mixed") {
		t.Errorf("expected multipart/mixed for attachments, got:\n%s", raw)
	}
	if !strings.Contains(raw, "invoice.pdf") {
		t.Errorf("expected invoice.pdf in attachment part, got:\n%s", raw)
	}
}

func TestSMTPSender_BuildMIMEMessage_NonASCII(t *testing.T) {
	cfg := config.SMTPAccountConfig{
		Host:     "smtp.example.org",
		Port:     587,
		Mail:     "noreply@example.org",
		FromName: "Поддержка",
	}

	sender := NewSMTPSender(&cfg, "Сайт")

	msg := &Message{
		To:       []string{"user@example.net"},
		Subject:  "Тестовое уведомление",
		BodyText: "Тестовое тело сообщения",
	}

	raw := string(sender.buildMIMEMessage(msg))

	if !strings.Contains(raw, "=?UTF-8?b?") {
		t.Errorf("expected RFC 2047 encoded subject, got:\n%s", raw)
	}
}

func TestSender_DefaultRetryDelay(t *testing.T) {
	d0 := defaultRetryDelay(0)
	if d0 != 200*time.Millisecond {
		t.Fatalf("expected 200ms, got %v", d0)
	}
	d2 := defaultRetryDelay(2)
	if d2 != 600*time.Millisecond {
		t.Fatalf("expected 600ms, got %v", d2)
	}
}

func TestMessage_HasRecipients_And_ExtractEmailAddress(t *testing.T) {
	hasRecipientsTests := []struct {
		msg  *Message
		name string
		want bool
	}{
		{name: "nil_message", msg: nil, want: false},
		{name: "empty_recipients", msg: &Message{}, want: false},
		{name: "to_only", msg: &Message{To: []string{"to@alpha.example"}}, want: true},
		{name: "cc_only", msg: &Message{CC: []string{"cc@beta.example"}}, want: true},
		{name: "bcc_only", msg: &Message{BCC: []string{"bcc@gamma.example"}}, want: true},
		{name: "blank_to_only", msg: &Message{To: []string{" ", ""}}, want: false},
		{name: "control_characters_only", msg: &Message{CC: []string{"\r\n\x00"}}, want: false},
		{name: "blank_to_with_valid_bcc", msg: &Message{To: []string{""}, BCC: []string{"bcc@delta.example"}}, want: true},
	}

	for _, tt := range hasRecipientsTests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.msg.HasRecipients(); got != tt.want {
				t.Errorf("HasRecipients() = %v, want %v", got, tt.want)
			}
		})
	}

	extractTests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty_string", raw: "   \r\n", want: ""},
		{name: "plain_email", raw: "user@alpha.example", want: "user@alpha.example"},
		{name: "display_name_angle_brackets", raw: "Jane Doe <jane@beta.example>", want: "jane@beta.example"},
		{name: "utf8_display_name", raw: "Иван Петров <ivan@gamma.example>", want: "ivan@gamma.example"},
		{name: "malformed_fallback_sanitized", raw: "  not-an-address\r\n ", want: "not-an-address"},
	}

	for _, tt := range extractTests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExtractEmailAddress(tt.raw); got != tt.want {
				t.Errorf("ExtractEmailAddress(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestMessage_UniqueRecipients(t *testing.T) {
	tests := []struct {
		msg  *Message
		name string
		want []string
	}{
		{name: "nil_message", msg: nil, want: nil},
		{name: "empty_message", msg: &Message{}, want: nil},
		{name: "blank_and_control_only", msg: &Message{To: []string{" ", "\r\n\x00"}, CC: []string{""}}, want: nil},
		{
			name: "deduplicates_case_insensitively_preserving_first_case_and_order",
			msg: &Message{
				To:  []string{"Alice <Alice@Alpha.Example>", " ", "bob@beta.example"},
				CC:  []string{"alice@alpha.example", "Carol <Carol@Gamma.Example>"},
				BCC: []string{"BOB@BETA.EXAMPLE", "dave@delta.example"},
			},
			want: []string{"Alice@Alpha.Example", "bob@beta.example", "Carol@Gamma.Example", "dave@delta.example"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.msg.UniqueRecipients()
			if len(got) != len(tt.want) {
				t.Fatalf("UniqueRecipients() = %v, want %v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("UniqueRecipients()[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}
