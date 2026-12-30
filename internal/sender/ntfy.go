package sender

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/webstudiobond/go-notifier/internal/config"
)

// NtfySender dispatches notifications to ntfy instances.
type NtfySender struct {
	client   *http.Client
	name     string
	baseURL  string
	topic    string
	token    string
	siteName string
}

// NewNtfySender creates an initialized NtfySender driver.
func NewNtfySender(name, baseURL, topic, token, siteName string) *NtfySender {
	return &NtfySender{
		client:   newDefaultHTTPClient(),
		name:     normalizeSenderName(name, config.ChannelTypeNtfy),
		baseURL:  strings.TrimRight(baseURL, "/"),
		topic:    topic,
		token:    token,
		siteName: siteName,
	}
}

// Name returns the driver identifier.
func (s *NtfySender) Name() string {
	return s.name
}

// Send delivers notification messages and optional attachments to ntfy.
func (s *NtfySender) Send(ctx context.Context, msg *Message, sendAttachments bool) error {
	content := msg.BodyText
	if content == "" {
		content = msg.BodyHTML
	}
	title := fmt.Sprintf("[%s] %s", s.siteName, msg.Subject)

	if err := s.sendTextMessage(ctx, title, content); err != nil {
		return err
	}

	if sendAttachments && len(msg.Attachments) > 0 {
		for _, att := range msg.Attachments {
			if err := s.sendFile(ctx, title, att); err != nil {
				return err
			}
		}
	}
	return nil
}

func encodeHTTPHeader(value string) string {
	encoded := encodeMIMEHeader(sanitizeHeaderValue(value))
	return strings.ReplaceAll(encoded, "\r\n ", " ")
}

func (s *NtfySender) topicEndpoint() string {
	return s.baseURL + "/" + url.PathEscape(s.topic)
}

func (s *NtfySender) sendTextMessage(ctx context.Context, title, content string) error {
	endpoint := s.topicEndpoint()

	return executeHTTPRetry(ctx, s.client, config.ChannelTypeNtfy, func() (*http.Request, error) {
		req, err := newSanitizedRequest(ctx, http.MethodPost, endpoint, "ntfy", strings.NewReader(content))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Title", encodeHTTPHeader(title))
		if s.token != "" {
			req.Header.Set("Authorization", "Bearer "+s.token)
		}
		return req, nil
	})
}

func (s *NtfySender) sendFile(ctx context.Context, title string, att Attachment) error {
	data, err := base64.StdEncoding.DecodeString(att.ContentBase64)
	if err != nil {
		return fmt.Errorf("decode ntfy attachment %s: %w", att.Filename, err)
	}

	endpoint := s.topicEndpoint()

	return executeHTTPRetry(ctx, s.client, config.ChannelTypeNtfy, func() (*http.Request, error) {
		req, err := newSanitizedRequest(ctx, http.MethodPost, endpoint, "ntfy file", bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Title", encodeHTTPHeader(fmt.Sprintf("%s: %s", title, att.Filename)))
		req.Header.Set("Filename", encodeHTTPHeader(att.Filename))
		if s.token != "" {
			req.Header.Set("Authorization", "Bearer "+s.token)
		}
		return req, nil
	})
}
