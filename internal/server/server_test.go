package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/ratelimit"
	"github.com/webstudiobond/go-notifier/internal/router"
	"github.com/webstudiobond/go-notifier/internal/sender"
)

func TestNewServer_SocketPath(t *testing.T) {
	tests := []struct {
		name       string
		socketPath string
		want       string
	}{
		{name: "explicit path is kept", socketPath: "/tmp/notify-custom.sock", want: "/tmp/notify-custom.sock"},
		{name: "empty path falls back to the default", socketPath: "", want: config.DefaultSocketPath},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := NewServer(tt.socketPath, testConfig(0), nil, nil)
			assertEqual(t, "socket path", srv.socketPath, tt.want)
		})
	}
}

func TestNewServer_AttachmentLimit(t *testing.T) {
	assertEqual(t, "max MB", NewServer("", testConfig(7), nil, nil).maxMB, 7)
	assertEqual(t, "nil config max MB", NewServer("", nil, nil, nil).maxMB, 0)
	assertEqual(t, "dispatch timeout", NewServer("", testConfig(0), nil, nil).dispatchTimeout, 12*time.Second)
}

func TestServer_EffectiveMaxBodyBytes(t *testing.T) {
	tests := []struct {
		name     string
		maxMB    int
		override int64
		want     int64
	}{
		{name: "negative max MB uses default floor", maxMB: -1, want: defaultMaxBodyBytes},
		{name: "zero max MB uses default floor", maxMB: 0, want: defaultMaxBodyBytes},
		{name: "small max MB uses default floor", maxMB: 1, want: defaultMaxBodyBytes},
		{name: "default max MB uses default floor", maxMB: 10, want: defaultMaxBodyBytes},
		{
			name:  "elevated max MB scales with base64 overhead",
			maxMB: 20,
			want:  int64(base64.StdEncoding.EncodedLen(20*bytesPerMB)) + maxBodyOverheadBytes,
		},
		{name: "ceiling boundary caps at hard max", maxMB: 64, want: hardMaxBodyBytes},
		{name: "huge max MB caps at hard max without overflow", maxMB: math.MaxInt, want: hardMaxBodyBytes},
		{name: "explicit override takes precedence", maxMB: 10, override: 256, want: 256},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := NewServer("", testConfig(tt.maxMB), nil, nil)
			srv.maxBodyBytes = tt.override
			assertEqual(t, "effective max body bytes", srv.effectiveMaxBodyBytes(), tt.want)
		})
	}
}

func TestServer_HandleNotify_OversizedRequestBody(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantError  string
		wantStatus int
		wantSMTP   int
		wantWarn   bool
	}{
		{
			name:       "payload exceeding body limit returns 413 without leaking recipient",
			body:       `{"to":["victim@hidden.example"],"subject":"Oversized","body_text":"` + strings.Repeat("x", 160) + `"}`,
			wantStatus: http.StatusRequestEntityTooLarge,
			wantError:  "request body exceeds size limit",
			wantWarn:   true,
		},
		{
			name:       "payload within body limit succeeds",
			body:       `{"to":["ok@alpha.example"],"subject":"Ok","body_text":"Hello"}`,
			wantStatus: http.StatusOK,
			wantSMTP:   1,
		},
		{
			name:       "malformed json within body limit returns bad request",
			body:       `{invalid`,
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid request body",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			smtp := newMockSender("smtp", nil)
			cfg := testConfig(10)
			srv := NewServer("", cfg, router.NewRouter(cfg, smtp, nil), ratelimit.NewLimiter(10, 10))
			srv.maxBodyBytes = 128
			logs := captureLogs(t, slog.LevelWarn)

			rec := postNotify(srv, "/notify", tt.body)

			assertEqual(t, "status", rec.Code, tt.wantStatus)
			payload := decodeResponse(t, rec)
			if tt.wantError != "" {
				assertEqual(t, "error", strings.Contains(payload.Error, tt.wantError), true)
			}
			assertEqual(t, "smtp calls", smtp.calls(), tt.wantSMTP)
			if tt.wantWarn {
				assertEqual(t, "exact 413 error", payload.Error, "request body exceeds size limit")
				assertEqual(t, "warn message", strings.Contains(logs.String(), `"msg":"rejected oversized notification request"`), true)
				assertEqual(t, "limit logged", strings.Contains(logs.String(), `"limit_bytes":128`), true)
				assertEqual(t, "recipient redacted", strings.Contains(logs.String(), "victim@hidden.example"), false)
				assertEqual(t, "body redacted", strings.Contains(logs.String(), "xxxxxxxx"), false)
			}
		})
	}
}

func TestServer_ValidateAttachments_HugeMaxMBNoOverflow(t *testing.T) {
	srv := NewServer("", testConfig(math.MaxInt), nil, nil)
	att := []sender.Attachment{{
		Filename:      "small.txt",
		ContentBase64: base64.StdEncoding.EncodeToString([]byte("small payload")),
	}}
	assertEqual(t, "validation error", srv.validateAttachments(att), "")
}

func TestServer_HandleNotify_DispatchTimeout(t *testing.T) {
	var sawDeadline bool
	smtp := newMockSender("smtp", nil)
	smtp.sendFunc = func(ctx context.Context, _ *sender.Message, _ bool) error {
		_, sawDeadline = ctx.Deadline()
		<-ctx.Done()
		return ctx.Err()
	}

	cfg := testConfig(0)
	r := router.NewRouter(cfg, smtp, nil)
	srv := NewServer("", cfg, r, ratelimit.NewLimiter(10, 10))
	srv.dispatchTimeout = 25 * time.Millisecond

	start := time.Now()
	rec := postNotify(srv, "/notify", `{"to":["timeout@alpha.example"],"subject":"Slow","body_text":"Wait"}`)
	elapsed := time.Since(start)

	assertEqual(t, "status", rec.Code, http.StatusBadGateway)
	assertEqual(t, "error", decodeResponse(t, rec).Error, "dispatch failed")
	assertEqual(t, "deadline passed", sawDeadline, true)
	assertEqual(t, "prompt timeout", elapsed < time.Second, true)
}

func TestServer_HandleNotify_NilRouterAndZeroTimeout(t *testing.T) {
	srv := NewServer("", testConfig(0), nil, ratelimit.NewLimiter(10, 10))
	srv.dispatchTimeout = 0

	assertEqual(t, "effective dispatch timeout", srv.effectiveDispatchTimeout(), defaultDispatchTimeout)

	rec := postNotify(srv, "/notify", `{"to":["nilrouter@alpha.example"],"subject":"Check","body_text":"Body"}`)
	assertEqual(t, "status", rec.Code, http.StatusBadGateway)
	assertEqual(t, "error", decodeResponse(t, rec).Error, "dispatch failed")
}

func TestServer_HandleNotify_DispatchErrorRedactsErrorLog(t *testing.T) {
	marker := "secret-relay.example:587 rcpt=victim@hidden.example"
	smtp := newMockSender("smtp", errors.New(marker))
	cfg := testConfig(0)
	r := router.NewRouter(cfg, smtp, nil)
	srv := NewServer("", cfg, r, ratelimit.NewLimiter(10, 10))

	errorLogs := captureLogs(t, slog.LevelError)
	rec := postNotify(srv, "/notify", `{"to":["victim@hidden.example"],"subject":"Notice","body_text":"Body"}`)
	assertEqual(t, "status", rec.Code, http.StatusBadGateway)
	assertEqual(t, "error log contains timed_out", strings.Contains(errorLogs.String(), `"timed_out":false`), true)
	assertEqual(t, "error log leaks marker", strings.Contains(errorLogs.String(), "secret-relay.example"), false)
	assertEqual(t, "error log leaks victim", strings.Contains(errorLogs.String(), "victim@hidden.example"), false)

	debugLogs := captureLogs(t, slog.LevelDebug)
	rec2 := postNotify(srv, "/notify", `{"to":["victim@hidden.example"],"subject":"Notice","body_text":"Body"}`)
	assertEqual(t, "debug status", rec2.Code, http.StatusBadGateway)
	assertEqual(t, "debug log contains detail", strings.Contains(debugLogs.String(), "secret-relay.example"), true)
}

func TestServer_HandleHealthz(t *testing.T) {
	srv := NewServer("", testConfig(0), nil, nil)

	rec := get(srv, "/healthz")

	assertEqual(t, "status", rec.Code, http.StatusOK)
	assertEqual(t, "payload", decodeResponse(t, rec).Status, "ok")
}

func TestServer_HandleNotify(t *testing.T) {
	oversized := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("A"), 2*1024*1024))
	small := base64.StdEncoding.EncodeToString([]byte("sample attachment"))
	channelName := "ops-channel"
	routing := channelRouting(channelName,
		"admin@alpha.example", "admin@beta.example", "admin@gamma.example", "admin@delta.example",
		"admin@rate.example", "admin@smtp-fail.example", "admin@channel-fail.example",
	)

	tests := []struct {
		smtpErr    error
		channelErr error
		name       string
		body       string
		wantError  string
		maxMB      int
		wantStatus int
		exhausted  bool
		rootPath   bool
		unrouted   bool
	}{
		{
			name:       "valid notify dispatch to slash endpoint",
			body:       `{"to":["admin@alpha.example"],"subject":"Test","body_text":"Hello"}`,
			maxMB:      10,
			wantStatus: http.StatusOK,
			rootPath:   true,
		},
		{
			name:       "valid notify dispatch to notify endpoint",
			body:       `{"to":["admin@beta.example"],"subject":"Alert","body_text":"Notice"}`,
			maxMB:      10,
			wantStatus: http.StatusOK,
		},
		{
			name:       "bcc only recipients are accepted",
			body:       `{"bcc":["hidden@bcc.example"],"subject":"Blind","body_text":"Notice"}`,
			maxMB:      10,
			wantStatus: http.StatusOK,
			unrouted:   true,
		},
		{
			name:       "cc only recipients are accepted",
			body:       `{"cc":["copy@cc.example"],"subject":"Copy","body_text":"Notice"}`,
			maxMB:      10,
			wantStatus: http.StatusOK,
			unrouted:   true,
		},
		{
			name:       "unrouted recipient reaches smtp only",
			body:       `{"to":["customer@example.org"],"subject":"Password reset","body_text":"Link"}`,
			maxMB:      10,
			wantStatus: http.StatusOK,
			unrouted:   true,
		},
		{
			name:       "invalid json payload returns bad request",
			body:       `{not valid json}`,
			maxMB:      10,
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid request body",
		},
		{
			name:       "empty notification returns bad request",
			body:       `{"to":["admin@empty.example"],"subject":"","body_text":""}`,
			maxMB:      10,
			wantStatus: http.StatusBadRequest,
			wantError:  "empty notification: subject or body is required",
		},
		{
			name:       "missing recipients return bad request",
			body:       `{"subject":"Push Alert","body_text":"Notice"}`,
			maxMB:      10,
			wantStatus: http.StatusBadRequest,
			wantError:  router.ErrMissingSMTPRecipients.Error(),
		},
		{
			name:       "blank recipients return bad request",
			body:       `{"to":[" "],"subject":"Blank","body_text":"Notice"}`,
			maxMB:      10,
			wantStatus: http.StatusBadRequest,
			wantError:  router.ErrMissingSMTPRecipients.Error(),
		},
		{
			name:       "oversized attachment returns request entity too large",
			body:       `{"to":["admin@gamma.example"],"subject":"Big File","attachments":[{"filename":"big.bin","content_base64":"` + oversized + `"}]}`,
			maxMB:      1,
			wantStatus: http.StatusRequestEntityTooLarge,
			wantError:  "exceeds size limit",
		},
		{
			name:       "attachment within size limit succeeds",
			body:       `{"to":["admin@delta.example"],"subject":"Small File","attachments":[{"filename":"ok.txt","content_base64":"` + small + `"}]}`,
			maxMB:      5,
			wantStatus: http.StatusOK,
		},
		{
			name:       "rate limit exceeded returns too many requests",
			body:       `{"to":["admin@rate.example"],"subject":"Rate Limit Test"}`,
			maxMB:      10,
			wantStatus: http.StatusTooManyRequests,
			exhausted:  true,
		},
		{
			name:       "smtp dispatch error returns bad gateway",
			body:       `{"to":["admin@smtp-fail.example"],"subject":"Dispatch Error"}`,
			smtpErr:    errors.New("connection refused"),
			channelErr: errors.New("channel unavailable"),
			maxMB:      10,
			wantStatus: http.StatusBadGateway,
			wantError:  "dispatch failed",
		},
		{
			name:       "messenger dispatch error does not affect the response",
			body:       `{"to":["admin@channel-fail.example"],"subject":"Channel Error"}`,
			channelErr: errors.New("channel unavailable"),
			maxMB:      10,
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			smtp := newMockSender("smtp", tt.smtpErr)
			channel := newMockSender(channelName, tt.channelErr)
			cfg := testConfig(tt.maxMB, routing...)
			r := router.NewRouter(cfg, smtp, map[string]sender.Sender{channelName: channel})
			limiter := ratelimit.NewLimiter(10, 10)
			if tt.exhausted {
				limiter = ratelimit.NewLimiter(1, 1)
				if !limiter.Allow() {
					t.Fatal("expected the first rate limit token to be allowed")
				}
			}
			srv := NewServer("", cfg, r, limiter)
			endpoint := "/notify"
			if tt.rootPath {
				endpoint = "/"
			}

			rec := postNotify(srv, endpoint, tt.body)

			assertEqual(t, "status", rec.Code, tt.wantStatus)
			payload := decodeResponse(t, rec)
			if tt.wantError != "" {
				assertEqual(t, "error", strings.Contains(payload.Error, tt.wantError), true)
			}
			if tt.wantStatus == http.StatusBadGateway {
				assertEqual(t, "exact 502 error", payload.Error, "dispatch failed")
				assertEqual(t, "leaks smtp error", strings.Contains(payload.Error, "connection refused"), false)
				assertEqual(t, "leaks channel error", strings.Contains(payload.Error, "channel unavailable"), false)
			}
			assertEqual(t, "delivered status", payload.Status == "delivered", tt.wantStatus == http.StatusOK)
			wantDispatches := tt.wantStatus == http.StatusOK || tt.wantStatus == http.StatusBadGateway
			if wantDispatches {
				assertEqual(t, "drain", drainRouter(t, r), error(nil))
			}
			assertEqual(t, "smtp calls", smtp.calls() > 0, wantDispatches)
			assertEqual(t, "channel calls", channel.calls() > 0, wantDispatches && !tt.unrouted)
		})
	}
}

func TestServer_HandleNotify_ReturnsBeforeMessengerCompletes(t *testing.T) {
	release := make(chan struct{})
	channel := newMockSender("ops-channel", nil)
	channel.sendFunc = func(ctx context.Context, _ *sender.Message, _ bool) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	cfg := testConfig(0, channelRouting(channel.Name(), "admin@async.example")...)
	r := router.NewRouter(cfg, newMockSender("smtp", nil), map[string]sender.Sender{channel.Name(): channel})
	srv := NewServer("", cfg, r, ratelimit.NewLimiter(10, 10))

	start := time.Now()
	rec := postNotify(srv, "/notify", `{"to":["admin@async.example"],"subject":"Async","body_text":"Body"}`)
	elapsed := time.Since(start)
	close(release)

	assertEqual(t, "status", rec.Code, http.StatusOK)
	assertEqual(t, "delivered status", decodeResponse(t, rec).Status, "delivered")
	assertEqual(t, "prompt response", elapsed < 500*time.Millisecond, true)
	assertEqual(t, "drain", drainRouter(t, r), error(nil))
	assertEqual(t, "channel calls", channel.calls(), 1)
}

func TestServer_HandleNotify_MessengerFailureIsRedactedInLogs(t *testing.T) {
	channelName := "ops-channel"
	marker := "403 Forbidden for chat -1002003004005 via 192.0.2.9"
	recipient := "victim@alpha.example"
	tests := []struct {
		name       string
		level      slog.Level
		wantDetail bool
	}{
		{name: "warn and error levels hide delivery details", level: slog.LevelWarn},
		{name: "debug level carries delivery details", level: slog.LevelDebug, wantDetail: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := newMockSender(channelName, errors.New(marker))
			cfg := testConfig(0, channelRouting(channelName, recipient)...)
			r := router.NewRouter(cfg, newMockSender("smtp", nil), map[string]sender.Sender{channelName: channel})
			srv := NewServer("", cfg, r, ratelimit.NewLimiter(10, 10))
			logs := captureLogs(t, tt.level)

			rec := postNotify(srv, "/notify", `{"to":["`+recipient+`"],"subject":"Notice","body_text":"Body"}`)

			assertEqual(t, "status", rec.Code, http.StatusOK)
			assertEqual(t, "delivered status", decodeResponse(t, rec).Status, "delivered")
			assertEqual(t, "drain", drainRouter(t, r), error(nil))
			assertEqual(t, "channel calls", channel.calls(), 1)
			failure := logLine(logs.String(), `"msg":"messenger delivery failed"`)
			assertEqual(t, "failure logged", failure != "", true)
			assertEqual(t, "channel named", strings.Contains(failure, `"channel":"`+channelName+`"`), true)
			assertEqual(t, "not classified as timeout", strings.Contains(failure, `"timed_out":false`), true)
			assertEqual(t, "detail presence", strings.Contains(logs.String(), marker), tt.wantDetail)
			assertEqual(t, "recipient presence", strings.Contains(logs.String(), recipient), tt.wantDetail)
			assertEqual(t, "host kept out of failure line", strings.Contains(failure, "192.0.2.9"), false)
			assertEqual(t, "chat id kept out of failure line", strings.Contains(failure, "-1002003004005"), false)
		})
	}
}

func TestServer_Notify_RejectionsDoNotLogRecipients(t *testing.T) {
	marker := "silent.example"
	tests := []struct {
		name string
		body string
	}{
		{
			name: "empty notification",
			body: `{"to":["watch@silent.example"],"cc":["copy@silent.example"],"bcc":["hidden@silent.example"],"subject":"  ","body_text":""}`,
		},
		{
			name: "missing recipients",
			body: `{"reply_to":"watch@silent.example","subject":"Alert","body_text":"Notice"}`,
		},
		{
			name: "blank recipients",
			body: `{"to":[" "],"reply_to":"watch@silent.example","subject":"Alert","body_text":"Notice"}`,
		},
	}
	srv := NewServer("", testConfig(10), nil, nil)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t, slog.LevelWarn)

			rec := postNotify(srv, "/notify", tt.body)

			assertEqual(t, "status", rec.Code, http.StatusBadRequest)
			assertEqual(t, "rejection logged", strings.Contains(logs.String(), `"level":"WARN"`), true)
			assertEqual(t, "recipient address in warn logs", strings.Contains(logs.String(), marker), false)
		})
	}
}

func TestServer_Notify_ForwardsRecipientsAndFollowsLogLevel(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		wantCC       []string
		wantBCC      []string
		level        slog.Level
		wantDebugLog bool
	}{
		{
			name:         "debug level emits verbose logs and forwards cc bcc",
			level:        slog.LevelDebug,
			body:         `{"to":["info@alpha.example"],"cc":["copy@beta.example"],"bcc":["hidden@gamma.example"],"subject":"Form Copy","body_text":"Body"}`,
			wantCC:       []string{"copy@beta.example"},
			wantBCC:      []string{"hidden@gamma.example"},
			wantDebugLog: true,
		},
		{
			name:    "info level suppresses debug logs for bcc only smtp",
			level:   slog.LevelInfo,
			body:    `{"to":[],"bcc":["onlybcc@delta.example"],"subject":"BCC Only","body_text":"Hidden body"}`,
			wantBCC: []string{"onlybcc@delta.example"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t, tt.level)
			smtp := newMockSender("smtp", nil)
			srv := NewServer("", testConfig(10), router.NewRouter(testConfig(0), smtp, nil), ratelimit.NewLimiter(10, 10))

			rec := postNotify(srv, "/notify", tt.body)

			assertEqual(t, "status", rec.Code, http.StatusOK)
			received := smtp.message(0)
			assertEqual(t, "cc", slices.Equal(received.CC, tt.wantCC), true)
			assertEqual(t, "bcc", slices.Equal(received.BCC, tt.wantBCC), true)
			assertEqual(t, "debug log presence", strings.Contains(logs.String(), "received notification request"), tt.wantDebugLog)
		})
	}
}

func TestServer_Notify_CompletelyEmpty_BadRequest(t *testing.T) {
	srv := NewServer("", testConfig(0), router.NewRouter(testConfig(0), nil, nil), ratelimit.NewLimiter(10, 10))

	tests := []struct {
		name string
		body string
	}{
		{name: "empty json", body: `{}`},
		{name: "empty fields", body: `{"subject":"","body_text":"","body_html":""}`},
		{name: "whitespace fields", body: `{"subject":"  ","body_text":"\n\t","body_html":"   "}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postNotify(srv, "/notify", tt.body)

			assertEqual(t, "status", rec.Code, http.StatusBadRequest)
			assertEqual(t, "error", decodeResponse(t, rec).Error, "empty notification: subject or body is required")
		})
	}
}

func TestServer_ListenerLifecycle(t *testing.T) {
	channel := newMockSender("lifecycle-ch", nil)
	cfg := testConfig(5, channelRouting(channel.Name(), "lifecycle@example.com")...)
	r := router.NewRouter(cfg, channel, nil)
	srv := NewServer("memory.sock", cfg, r, ratelimit.NewLimiter(10, 10))
	memLn := newMemoryListener()

	serverErr := make(chan error, 1)
	go func() {
		serverErr <- srv.Serve(memLn)
	}()

	client := &http.Client{
		Transport: &http.Transport{DialContext: memLn.DialContext},
		Timeout:   5 * time.Second,
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://unix/healthz", http.NoBody)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("execute request: %v", err)
	}
	assertEqual(t, "close body", resp.Body.Close(), error(nil))
	assertEqual(t, "status", resp.StatusCode, http.StatusOK)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	assertEqual(t, "shutdown", srv.Shutdown(shutdownCtx), error(nil))
	assertEqual(t, "close listener", memLn.Close(), error(nil))
	assertEqual(t, "serve result", <-serverErr, error(nil))
}

func TestServer_ListenAndServe_Success(t *testing.T) {
	sockPath := socketPathForTest(t, "test_live_success.sock")
	srv := NewServer(sockPath, testConfig(0), nil, nil)

	errChan := make(chan error, 1)
	go func() {
		errChan <- srv.ListenAndServe(t.Context())
	}()

	var mode os.FileMode
	for range 50 {
		if info, statErr := os.Stat(sockPath); statErr == nil && info.Mode()&os.ModeSocket != 0 {
			mode = info.Mode()
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if mode == 0 {
		t.Fatal("socket file was not created")
	}
	assertEqual(t, "socket permissions", mode.Perm(), os.FileMode(0o600))

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	assertEqual(t, "shutdown", srv.Shutdown(shutdownCtx), error(nil))
	assertEqual(t, "ListenAndServe", <-errChan, error(nil))
	assertEqual(t, "socket removed", fileExists(sockPath), false)
}

func TestServer_ListenAndServe_Errors(t *testing.T) {
	origChmod, origListen := socketChmod, socketListen
	t.Cleanup(func() {
		socketChmod, socketListen = origChmod, origListen
	})

	notADirFile := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(notADirFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	staleDir := filepath.Join(t.TempDir(), "staledir")
	if err := os.Mkdir(staleDir, 0o750); err != nil {
		t.Fatalf("create directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "child"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write child: %v", err)
	}

	tests := []struct {
		setup         func(srv *Server)
		name          string
		socketPath    string
		wantErr       string
		wantSecondErr string
		wantClosed    bool
	}{
		{
			name:       "create socket directory error",
			socketPath: filepath.Join(notADirFile, "sock.sock"),
			wantErr:    "create socket directory",
		},
		{
			name:       "remove stale socket error",
			socketPath: staleDir,
			wantErr:    "remove stale socket",
		},
		{
			name:       "listen error",
			socketPath: "test_listen.sock",
			setup:      func(*Server) { socketListen = mockFailingListen },
			wantErr:    "listen on unix socket",
		},
		{
			name:       "chmod error closes listener",
			socketPath: "test_chmod.sock",
			setup:      func(*Server) { socketChmod = mockFailingChmod },
			wantErr:    "chmod socket file: simulated chmod error",
			wantClosed: true,
		},
		{
			name:       "chmod and close errors are joined",
			socketPath: "test_chmod_close.sock",
			setup: func(*Server) {
				socketListen = mockListenerWithFailingClose
				socketChmod = mockFailingChmod
			},
			wantErr:       "chmod socket file: simulated chmod error",
			wantSecondErr: "close listener: simulated listener close error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			socketChmod, socketListen = origChmod, origListen
			tracked := &closeTrackingListener{}
			socketListen = listenReturning(tracked)
			srv := NewServer(tt.socketPath, testConfig(0), nil, nil)
			if tt.setup != nil {
				tt.setup(srv)
			}

			err := srv.ListenAndServe(t.Context())

			assertEqual(t, "error", err != nil && strings.Contains(err.Error(), tt.wantErr), true)
			if tt.wantSecondErr != "" {
				assertEqual(t, "second error", err != nil && strings.Contains(err.Error(), tt.wantSecondErr), true)
			}
			assertEqual(t, "listener closed", tracked.closed, tt.wantClosed)
		})
	}
}

func TestServer_Serve_Error(t *testing.T) {
	srv := NewServer("", testConfig(0), nil, nil)

	err := srv.Serve(&failingAcceptListener{})

	assertEqual(t, "error", err != nil && strings.Contains(err.Error(), "server error: simulated accept error"), true)
}

func TestServer_Shutdown_Branches(t *testing.T) {
	staleDir := filepath.Join(t.TempDir(), "staledir")
	if err := os.Mkdir(staleDir, 0o750); err != nil {
		t.Fatalf("create directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(staleDir, "child"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write child: %v", err)
	}

	tests := []struct {
		setup         func(t *testing.T, srv *Server) func()
		name          string
		socketPath    string
		wantErr       string
		wantSecondErr string
		hasTimeout    bool
		useRawServer  bool
	}{
		{name: "nil http server and empty socket", useRawServer: true},
		{
			name:       "shutdown http server error",
			socketPath: "test_shutdown.sock",
			setup:      startActiveServer,
			hasTimeout: true,
			wantErr:    "shutdown http server",
		},
		{
			name:         "cleanup socket file error",
			socketPath:   staleDir,
			useRawServer: true,
			wantErr:      "cleanup socket file",
		},
		{
			name:          "both errors joined",
			socketPath:    staleDir,
			setup:         startActiveServer,
			hasTimeout:    true,
			wantErr:       "shutdown http server",
			wantSecondErr: "cleanup socket file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var srv *Server
			if tt.useRawServer {
				srv = &Server{socketPath: tt.socketPath}
			} else {
				srv = NewServer(tt.socketPath, testConfig(0), nil, nil)
			}
			if tt.setup != nil {
				defer tt.setup(t, srv)()
			}

			ctx := context.Background()
			if tt.hasTimeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
				defer cancel()
			}

			err := srv.Shutdown(ctx)

			if tt.wantErr == "" {
				assertEqual(t, "unexpected error", err, error(nil))
				return
			}
			assertEqual(t, "error", err != nil && strings.Contains(err.Error(), tt.wantErr), true)
			if tt.wantSecondErr != "" {
				assertEqual(t, "second error", err != nil && strings.Contains(err.Error(), tt.wantSecondErr), true)
			}
		})
	}
}

func TestServer_WriteJSON_Error(t *testing.T) {
	fw := new(failingResponseWriter)

	writeJSON(fw, http.StatusOK, responsePayload{Status: "ok"})

	assertEqual(t, "content type", fw.Header().Get("Content-Type"), "application/json")
}

func TestDefaultSocketChmod_Error(t *testing.T) {
	err := defaultSocketChmod(filepath.Join(t.TempDir(), "nonexistent", "sock.sock"), 0o600)
	assertEqual(t, "error", err != nil, true)
}

func TestDefaultSocketListen(t *testing.T) {
	sockPath := socketPathForTest(t, "test_default_listen.sock")

	ln, err := defaultSocketListen(t.Context(), sockPath)

	if err != nil {
		t.Fatalf("expected successful default listen: %v", err)
	}
	assertEqual(t, "close listener", ln.Close(), error(nil))
}

func TestDefaultSocketListen_Error(t *testing.T) {
	_, err := defaultSocketListen(t.Context(), filepath.Join(t.TempDir(), "nonexistent", "sock.sock"))
	assertEqual(t, "error", err != nil, true)
}
