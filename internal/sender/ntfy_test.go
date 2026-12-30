package sender

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestNtfySender_Name(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "ntfy empty fallback", input: "", want: "ntfy"},
		{name: "ntfy whitespace fallback", input: " \t\t ", want: "ntfy"},
		{name: "ntfy custom name", input: "ntfy-orders", want: "ntfy-orders"},
		{name: "ntfy trimmed name", input: "  ntfy-internal  ", want: "ntfy-internal"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewNtfySender(tt.input, "https://ntfy-name.example.com", "alerts-name", "token-name", "Site Ntfy")
			if got := s.Name(); got != tt.want {
				t.Fatalf("Name() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNtfySender_FormattingAndBranches(t *testing.T) {
	tests := []struct {
		name        string
		bodyText    string
		bodyHTML    string
		wantContent string
		attach      bool
	}{
		{
			name:        "body_html_fallback_when_body_text_empty",
			bodyText:    "",
			bodyHTML:    "System alert HTML",
			wantContent: "System alert HTML",
			attach:      false,
		},
		{
			name:        "body_text_preferred_over_html",
			bodyText:    "Plain alert text",
			bodyHTML:    "<p>Html text</p>",
			wantContent: "Plain alert text",
			attach:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var recordedBody string
			var recordedTitle string
			mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				bodyBytes, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("failed to read body: %v", err)
				}
				recordedBody = string(bodyBytes)
				recordedTitle = r.Header.Get("Title")
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"id":"ok-fmt"}`)),
					Header:     make(http.Header),
				}, nil
			})

			sender := NewNtfySender("", "https://ntfy-fmt.example.org", "topic-fmt", "secret-fmt", "Site Ntfy")
			sender.client = &http.Client{Transport: mockTransport}

			msg := &Message{
				Subject:  "Subject A",
				BodyText: tt.bodyText,
				BodyHTML: tt.bodyHTML,
			}

			err := sender.Send(context.Background(), msg, tt.attach)
			if err != nil {
				t.Fatalf("unexpected Send error: %v", err)
			}
			if recordedBody != tt.wantContent {
				t.Errorf("expected body %q, got %q", tt.wantContent, recordedBody)
			}
			if recordedTitle != "[Site Ntfy] Subject A" {
				t.Errorf("expected title '[Site Ntfy] Subject A', got %q", recordedTitle)
			}
		})
	}
}

func TestNtfySender_Send_ErrorBranches(t *testing.T) {
	t.Run("send_text_message_error_aborts", func(t *testing.T) {
		mockTransport := roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Body:       io.NopCloser(strings.NewReader("server failure")),
				Header:     make(http.Header),
			}, nil
		})

		sender := NewNtfySender("", "https://ntfy-err1.example.net", "topic-err1", "token-err1", "Site Err")
		sender.client = &http.Client{Transport: mockTransport}

		msg := &Message{
			Subject:  "Alert Text Error",
			BodyText: "Some text payload",
		}

		err := sender.Send(context.Background(), msg, false)
		if err == nil || !strings.Contains(err.Error(), "ntfy returned status 500") {
			t.Fatalf("expected sendTextMessage error, got %v", err)
		}
	})

	t.Run("send_attachment_error_aborts", func(t *testing.T) {
		mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Filename") != "" {
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Body:       io.NopCloser(strings.NewReader("invalid attachment payload")),
					Header:     make(http.Header),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"id":"ok-att"}`)),
				Header:     make(http.Header),
			}, nil
		})

		sender := NewNtfySender("", "https://ntfy-err2.example.org", "topic-err2", "token-err2", "Site Err2")
		sender.client = &http.Client{Transport: mockTransport}

		msg := &Message{
			Subject:  "Alert With File",
			BodyText: "File notification",
			Attachments: []Attachment{
				{
					Filename:      "report.tsv",
					ContentBase64: base64.StdEncoding.EncodeToString([]byte("tsv\tdata")),
				},
			},
		}

		err := sender.Send(context.Background(), msg, true)
		if err == nil || !strings.Contains(err.Error(), "ntfy returned status 400") {
			t.Fatalf("expected sendFile error, got %v", err)
		}
	})
}

func TestNtfySender_SendTextMessage_Branches(t *testing.T) {
	t.Run("without_token_omits_authorization", func(t *testing.T) {
		var authHeader string
		mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			authHeader = r.Header.Get("Authorization")
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"id":"notoken"}`)),
				Header:     make(http.Header),
			}, nil
		})

		sender := NewNtfySender("", "https://ntfy-notoken.example.com", "public-topic", "", "Site Public")
		sender.client = &http.Client{Transport: mockTransport}

		err := sender.sendTextMessage(context.Background(), "Notice Title", "Notice Content")
		if err != nil {
			t.Fatalf("unexpected sendTextMessage error: %v", err)
		}
		if authHeader != "" {
			t.Errorf("expected empty Authorization header, got %q", authHeader)
		}
	})

	t.Run("request_creation_failure", func(t *testing.T) {
		badSender := NewNtfySender("", "https://ntfy-bad1.example.com/bad\x7fpath", "badtopic1", "badtok1", "Site Bad1")
		err := badSender.sendTextMessage(context.Background(), "Notice Bad", "Content Bad")
		if err == nil || !strings.Contains(err.Error(), "create ntfy request") {
			t.Fatalf("expected request creation error, got %v", err)
		}
	})
}

func TestNtfySender_SendFile_Branches(t *testing.T) {
	t.Run("corrupted_base64_returns_error", func(t *testing.T) {
		sender := NewNtfySender("", "https://ntfy-file1.example.net", "topic-file", "token-f1", "Site File1")
		att := Attachment{
			Filename:      "bad.bin",
			ContentBase64: "!!!not-valid-base64!!!",
		}
		err := sender.sendFile(context.Background(), "Title Corrupted", att)
		if err == nil || !strings.Contains(err.Error(), "decode ntfy attachment") {
			t.Fatalf("expected base64 decode error, got %v", err)
		}
	})

	t.Run("without_token_omits_authorization", func(t *testing.T) {
		var authHeader string
		var filenameHeader string
		mockTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			authHeader = r.Header.Get("Authorization")
			filenameHeader = r.Header.Get("Filename")
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"id":"file-ok"}`)),
				Header:     make(http.Header),
			}, nil
		})

		sender := NewNtfySender("", "https://ntfy-file2.example.org", "topic-file2", "", "Site File2")
		sender.client = &http.Client{Transport: mockTransport}

		att := Attachment{
			Filename:      "archive.tar",
			ContentBase64: base64.StdEncoding.EncodeToString([]byte("tarball")),
		}
		err := sender.sendFile(context.Background(), "Backup Title", att)
		if err != nil {
			t.Fatalf("unexpected sendFile error: %v", err)
		}
		if authHeader != "" {
			t.Errorf("expected empty Authorization header, got %q", authHeader)
		}
		if filenameHeader != "archive.tar" {
			t.Errorf("expected Filename header 'archive.tar', got %q", filenameHeader)
		}
	})

	t.Run("request_creation_failure", func(t *testing.T) {
		badSender := NewNtfySender("", "https://ntfy-bad2.example.net/bad\x7fpath", "badtopic2", "badtok2", "Site Bad2")
		att := Attachment{
			Filename:      "bundle.tar",
			ContentBase64: base64.StdEncoding.EncodeToString([]byte("bundle-data")),
		}
		err := badSender.sendFile(context.Background(), "Backup Bad", att)
		if err == nil || !strings.Contains(err.Error(), "create ntfy file request") {
			t.Fatalf("expected file request creation error, got %v", err)
		}
	})
}

func TestNtfySender_ErrorRedactsEndpointAndTopic(t *testing.T) {
	baseURL := "https://ntfy-private.example.org"
	topic := "private-orders-topic"
	s := NewNtfySender("ntfy-redact", baseURL, topic, "tok-redact", "Site Redact")
	s.client = &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	}

	err := s.sendTextMessage(context.Background(), "title", "body")
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected wrapped context.DeadlineExceeded, got %v", err)
	}
	if strings.Contains(err.Error(), baseURL) || strings.Contains(err.Error(), topic) {
		t.Fatalf("error leaked ntfy endpoint or topic: %v", err)
	}
}

func TestNtfySender_EncodesUTF8HeadersAndStripsCRLF(t *testing.T) {
	var gotTitle string
	var gotFilename string
	s := NewNtfySender("ntfy-utf8", "https://ntfy-utf8.example.org", "topic-utf8", "", "Site UTF8")
	s.client = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotTitle = r.Header.Get("Title")
			gotFilename = r.Header.Get("Filename")
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"id":"ok"}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	att := Attachment{
		Filename:      "отчёт\r\n.pdf",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("pdf")),
	}
	if err := s.sendFile(context.Background(), "Новый заказ\r\n#42", att); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(gotTitle, "=?UTF-8?b?") || strings.ContainsAny(gotTitle, "\r\n") {
		t.Fatalf("unexpected encoded Title header: %q", gotTitle)
	}
	if !strings.HasPrefix(gotFilename, "=?UTF-8?b?") || strings.ContainsAny(gotFilename, "\r\n") {
		t.Fatalf("unexpected encoded Filename header: %q", gotFilename)
	}
	if got := encodeHTTPHeader("Plain ASCII Title"); got != "Plain ASCII Title" {
		t.Fatalf("expected ASCII header unchanged, got %q", got)
	}
}
