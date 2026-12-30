package sender

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

type tgStepWriter struct {
	failOnStep  int
	currentStep int
}

func (s *tgStepWriter) Write(p []byte) (int, error) {
	s.currentStep++
	if s.currentStep == s.failOnStep {
		return 0, errors.New("simulated multipart write failure")
	}
	return len(p), nil
}

func mockFailingTelegramJSONMarshal(_ any) ([]byte, error) {
	return nil, errors.New("simulated json marshal failure")
}

func mockFailingTelegramHTTPRequestWithContext(_ context.Context, _, _ string, _ io.Reader) (*http.Request, error) {
	return nil, errors.New("simulated http request creation failure")
}

func mockStep1MultipartWriter(_ io.Writer) *multipart.Writer {
	return multipart.NewWriter(&tgStepWriter{failOnStep: 1})
}

func mockStep3MultipartWriter(_ io.Writer) *multipart.Writer {
	return multipart.NewWriter(&tgStepWriter{failOnStep: 3})
}

func mockStep4MultipartWriter(_ io.Writer) *multipart.Writer {
	return multipart.NewWriter(&tgStepWriter{failOnStep: 4})
}

func mockStep5MultipartWriter(_ io.Writer) *multipart.Writer {
	return multipart.NewWriter(&tgStepWriter{failOnStep: 5})
}

func TestTelegramSender_Name(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "telegram empty fallback", input: "", want: "telegram"},
		{name: "telegram whitespace fallback", input: "  \t ", want: "telegram"},
		{name: "telegram custom name", input: "tg-sales", want: "tg-sales"},
		{name: "telegram trimmed name", input: "  tg-ops  ", want: "tg-ops"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewTelegramSender(tt.input, "123456:ABCdef", "-100123456", "Site Alpha")
			if got := s.Name(); got != tt.want {
				t.Fatalf("Name() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTelegramSender_FormatMessage(t *testing.T) {
	tests := []struct {
		name        string
		subject     string
		bodyText    string
		bodyHTML    string
		wantContain []string
	}{
		{
			name:        "body_text_preferred_and_escapes_html_and_underscores",
			subject:     "Order from ivan_petrov@example.com",
			bodyText:    "Details: <b>bold</b> & utm_source=mail",
			bodyHTML:    "<p>Body HTML</p>",
			wantContain: []string{"<b>Subject:</b> Order from ivan_petrov@example.com", "&lt;b&gt;bold&lt;/b&gt; &amp; utm_source=mail"},
		},
		{
			name:        "body_html_fallback_is_escaped",
			subject:     "Subject HTML",
			bodyText:    "",
			bodyHTML:    "<p>Body HTML Fallback</p>",
			wantContain: []string{"<b>Subject:</b> Subject HTML", "&lt;p&gt;Body HTML Fallback&lt;/p&gt;"},
		},
		{
			name:        "long_subject_and_cyrillic_body_truncate_safely",
			subject:     strings.Repeat("Т", 300),
			bodyText:    strings.Repeat("Я", 4200),
			wantContain: []string{"...", "\n...(truncated)"},
		},
	}

	sender := NewTelegramSender("", "123456:ABCdef", "-100123456", "Format Site")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := &Message{
				Subject:  tt.subject,
				BodyText: tt.bodyText,
				BodyHTML: tt.bodyHTML,
			}
			formatted := sender.formatMessage(msg)
			if !utf8.ValidString(formatted) {
				t.Fatalf("formatted message contains invalid utf-8")
			}
			for _, exp := range tt.wantContain {
				if !strings.Contains(formatted, exp) {
					t.Fatalf("expected formatted message to contain %q, got:\n%s", exp, formatted)
				}
			}
		})
	}
}

func TestTelegramSender_SendTextMessage_UsesHTMLParseMode(t *testing.T) {
	var gotPayload tgMessagePayload
	s := NewTelegramSender("tg-html", "123456:ABCdef", "-100123456", "Site HTML")
	s.client = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
				t.Errorf("decode payload: %v", err)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	if err := s.sendTextMessage(context.Background(), "<b>hi</b>"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotPayload.ParseMode != "HTML" {
		t.Fatalf("ParseMode = %q, want %q", gotPayload.ParseMode, "HTML")
	}
}

func TestTelegramSender_FormatMessage_OversizedSiteName(t *testing.T) {
	s := NewTelegramSender("tg-long-site", "123456:ABCdef", "-100123456", strings.Repeat("С", 320))
	formatted := s.formatMessage(&Message{Subject: "Hi", BodyText: "Body"})
	if !utf8.ValidString(formatted) {
		t.Fatal("formatted message contains invalid utf-8")
	}
	if !strings.Contains(formatted, "...") {
		t.Fatalf("expected truncated site name with ellipsis, got %s", formatted)
	}
	if got := truncateUTF16("text", 0); got != "" {
		t.Fatalf("truncateUTF16(0) = %q, want empty", got)
	}
	if got := truncateUTF16("ok", 10); got != "ok" {
		t.Fatalf("truncateUTF16(10) = %q, want %q", got, "ok")
	}
}

func TestTelegramSender_Send_Branches(t *testing.T) {
	tests := []struct {
		mockTransport   roundTripFunc
		name            string
		wantErr         string
		attachments     []Attachment
		sendAttachments bool
	}{
		{
			name:            "send_text_only_without_attachments_flag",
			sendAttachments: false,
			attachments: []Attachment{
				{Filename: "doc-noatt.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("content"))},
			},
			mockTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/sendMessage") {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
						Header:     make(http.Header),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Body:       io.NopCloser(bytes.NewReader(nil)),
					Header:     make(http.Header),
				}, nil
			}),
		},
		{
			name:            "send_with_empty_attachments_slice",
			sendAttachments: true,
			attachments:     nil,
			mockTransport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
					Header:     make(http.Header),
				}, nil
			}),
		},
		{
			name:            "send_with_document_success",
			sendAttachments: true,
			attachments: []Attachment{
				{Filename: "doc-success.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("content"))},
			},
			mockTransport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
					Header:     make(http.Header),
				}, nil
			}),
		},
		{
			name:            "send_text_failure_aborts",
			sendAttachments: true,
			attachments: []Attachment{
				{Filename: "doc-txtfail.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("content"))},
			},
			mockTransport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Body:       io.NopCloser(strings.NewReader(`{"ok":false,"description":"bad request"}`)),
					Header:     make(http.Header),
				}, nil
			}),
			wantErr: "telegram returned status 400",
		},
		{
			name:            "send_document_failure_aborts",
			sendAttachments: true,
			attachments: []Attachment{
				{Filename: "doc-docfail.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("content"))},
			},
			mockTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/sendMessage") {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
						Header:     make(http.Header),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       io.NopCloser(strings.NewReader(`{"ok":false}`)),
					Header:     make(http.Header),
				}, nil
			}),
			wantErr: "telegram returned status 500",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sender := NewTelegramSender("", "123456:ABCdef", "-100123456", "Site Branches")
			sender.client = &http.Client{Transport: tt.mockTransport}

			msg := &Message{
				Subject:     "Branch Test",
				BodyText:    "Branch Body",
				Attachments: tt.attachments,
			}
			err := sender.Send(context.Background(), msg, tt.sendAttachments)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("unexpected error in %s: %v", tt.name, err)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
			}
		})
	}
}

func TestTelegramSender_SendTextMessage_Errors(t *testing.T) {
	tests := []struct {
		marshalHook func(any) ([]byte, error)
		reqHook     func(context.Context, string, string, io.Reader) (*http.Request, error)
		name        string
		wantErr     string
	}{
		{
			marshalHook: mockFailingTelegramJSONMarshal,
			name:        "marshal_failure",
			wantErr:     "marshal telegram payload",
		},
		{
			reqHook: mockFailingTelegramHTTPRequestWithContext,
			name:    "request_creation_failure",
			wantErr: "create telegram message request",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.marshalHook != nil {
				origMarshal := jsonMarshal
				defer func() { jsonMarshal = origMarshal }()
				jsonMarshal = tt.marshalHook
			}

			if tt.reqHook != nil {
				origReq := newHTTPRequestWithContext
				defer func() { newHTTPRequestWithContext = origReq }()
				newHTTPRequestWithContext = tt.reqHook
			}

			sender := NewTelegramSender("", "123456:ABCdef", "-100123456", "Site Errors")
			err := sender.sendTextMessage(context.Background(), "Hello test")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestTelegramSender_SendDocument_Errors(t *testing.T) {
	tests := []struct {
		multipartHook func(io.Writer) *multipart.Writer
		reqHook       func(context.Context, string, string, io.Reader) (*http.Request, error)
		name          string
		att           Attachment
		wantErr       string
	}{
		{
			name:    "corrupted_base64_error",
			att:     Attachment{Filename: "bad.txt", ContentBase64: "invalid-base64-%%%"},
			wantErr: "decode telegram attachment",
		},
		{
			multipartHook: mockStep1MultipartWriter,
			name:          "write_chat_id_field_error",
			att:           Attachment{Filename: "file-chat.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("data"))},
			wantErr:       "write telegram chat_id field",
		},
		{
			multipartHook: mockStep3MultipartWriter,
			name:          "create_form_file_error",
			att:           Attachment{Filename: "file-form.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("data"))},
			wantErr:       "create telegram document form file",
		},
		{
			multipartHook: mockStep4MultipartWriter,
			name:          "write_document_data_error",
			att:           Attachment{Filename: "file-data.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("data"))},
			wantErr:       "write telegram document data",
		},
		{
			multipartHook: mockStep5MultipartWriter,
			name:          "close_multipart_writer_error",
			att:           Attachment{Filename: "file-close.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("data"))},
			wantErr:       "close telegram multipart writer",
		},
		{
			reqHook: mockFailingTelegramHTTPRequestWithContext,
			name:    "request_creation_failure",
			att:     Attachment{Filename: "file-req.txt", ContentBase64: base64.StdEncoding.EncodeToString([]byte("data"))},
			wantErr: "create telegram document request",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.multipartHook != nil {
				origMP := newMultipartWriter
				defer func() { newMultipartWriter = origMP }()
				newMultipartWriter = tt.multipartHook
			}

			if tt.reqHook != nil {
				origReq := newHTTPRequestWithContext
				defer func() { newHTTPRequestWithContext = origReq }()
				newHTTPRequestWithContext = tt.reqHook
			}

			sender := NewTelegramSender("", "123456:ABCdef", "-100123456", "Site Doc Errors")
			err := sender.sendDocument(context.Background(), tt.att)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestTelegramSender_ErrorRedactsBotToken(t *testing.T) {
	token := "900000001:RedactedTestBotTokenValue000000001"
	s := NewTelegramSender("tg-redact", token, "-100123456", "Site Redact")
	s.client = &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	}

	err := s.sendTextMessage(context.Background(), "hello")
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected wrapped context.DeadlineExceeded, got %v", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaked telegram bot token: %v", err)
	}
}
