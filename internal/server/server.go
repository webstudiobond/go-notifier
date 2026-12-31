// Package server provides the Unix domain socket HTTP listener for dispatching notifications.
package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/ratelimit"
	"github.com/webstudiobond/go-notifier/internal/router"
	"github.com/webstudiobond/go-notifier/internal/sender"
)

func defaultSocketChmod(name string, mode os.FileMode) error {
	if err := os.Chmod(name, mode); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}
	return nil
}

func defaultSocketListen(ctx context.Context, socketPath string) (net.Listener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	return ln, nil
}

var (
	socketChmod  = defaultSocketChmod
	socketListen = defaultSocketListen
)

type responsePayload struct {
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

const (
	defaultDispatchTimeout = 12 * time.Second
	defaultMaxBodyBytes    = 16 * 1024 * 1024
	maxBodyOverheadBytes   = 2 * 1024 * 1024
	hardMaxBodyBytes       = 64 * 1024 * 1024
	bytesPerMB             = 1024 * 1024
)

// Server manages the Unix domain socket HTTP listener and handles incoming dispatch requests.
type Server struct {
	listener        net.Listener
	router          *router.Router
	limiter         *ratelimit.Limiter
	httpServer      *http.Server
	socketPath      string
	dispatchTimeout time.Duration
	maxBodyBytes    int64
	maxMB           int
}

// NewServer initializes a new Server instance.
func NewServer(socketPath string, cfg *config.Config, r *router.Router, l *ratelimit.Limiter) *Server {
	if socketPath == "" {
		socketPath = config.DefaultSocketPath
	}
	maxMB := 0
	if cfg != nil {
		maxMB = cfg.MaxAttachmentSizeMB
	}
	s := &Server{
		router:          r,
		limiter:         l,
		socketPath:      socketPath,
		dispatchTimeout: defaultDispatchTimeout,
		maxMB:           maxMB,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /notify", s.handleNotify)
	mux.HandleFunc("POST /", s.handleNotify)
	mux.HandleFunc("GET /healthz", s.handleHealthz)

	s.httpServer = &http.Server{
		Handler:      mux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second,
	}

	return s
}

// ServeHTTP implements http.Handler to allow executing requests against the server pipeline.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.httpServer.Handler.ServeHTTP(w, r)
}

// ListenAndServe binds the Unix domain socket and begins serving HTTP requests.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(s.socketPath), 0o750); err != nil {
		return fmt.Errorf("create socket directory: %w", err)
	}

	if err := os.Remove(s.socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale socket: %w", err)
	}

	ln, err := socketListen(ctx, s.socketPath)
	if err != nil {
		return fmt.Errorf("listen on unix socket %s: %w", s.socketPath, err)
	}
	s.listener = ln

	if err := socketChmod(s.socketPath, 0o600); err != nil {
		chmodErr := fmt.Errorf("chmod socket file: %w", err)
		if closeErr := ln.Close(); closeErr != nil {
			return errors.Join(chmodErr, fmt.Errorf("close listener: %w", closeErr))
		}
		return chmodErr
	}

	return s.Serve(ln)
}

// Serve begins accepting HTTP requests on the provided listener.
func (s *Server) Serve(ln net.Listener) error {
	s.listener = ln
	if err := s.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("server error: %w", err)
	}
	return nil
}

// Shutdown gracefully terminates the HTTP server and cleans up the Unix socket.
func (s *Server) Shutdown(ctx context.Context) error {
	var errs []error
	if s.httpServer != nil {
		if err := s.httpServer.Shutdown(ctx); err != nil {
			errs = append(errs, fmt.Errorf("shutdown http server: %w", err))
		}
	}
	if s.socketPath != "" {
		if err := os.Remove(s.socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("cleanup socket file: %w", err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, responsePayload{Status: "ok"})
}

func (s *Server) validateAttachments(attachments []sender.Attachment) string {
	if s.maxMB <= 0 || len(attachments) == 0 {
		return ""
	}
	maxBytes := int64(hardMaxBodyBytes)
	if s.maxMB < hardMaxBodyBytes/bytesPerMB {
		maxBytes = int64(s.maxMB) * bytesPerMB
	}
	for _, att := range attachments {
		decodedLen := int64(base64.StdEncoding.DecodedLen(len(att.ContentBase64)))
		if decodedLen > maxBytes {
			return fmt.Sprintf("attachment %s exceeds size limit (%d MB)", att.Filename, s.maxMB)
		}
	}
	return ""
}

func (s *Server) effectiveMaxBodyBytes() int64 {
	if s.maxBodyBytes > 0 {
		return s.maxBodyBytes
	}
	if s.maxMB <= 0 {
		return defaultMaxBodyBytes
	}
	if s.maxMB >= hardMaxBodyBytes/bytesPerMB {
		return hardMaxBodyBytes
	}
	limit := int64(base64.StdEncoding.EncodedLen(s.maxMB*bytesPerMB)) + maxBodyOverheadBytes
	return min(max(limit, defaultMaxBodyBytes), hardMaxBodyBytes)
}

func (s *Server) effectiveDispatchTimeout() time.Duration {
	if s.dispatchTimeout > 0 {
		return s.dispatchTimeout
	}
	return defaultDispatchTimeout
}

func (s *Server) handleNotify(w http.ResponseWriter, r *http.Request) {
	if s.limiter != nil && !s.limiter.Allow() {
		slog.Warn("notification rate limit exceeded")
		writeJSON(w, http.StatusTooManyRequests, responsePayload{Error: "rate limit exceeded"})
		return
	}

	limit := s.effectiveMaxBodyBytes()
	r.Body = http.MaxBytesReader(w, r.Body, limit)

	var msg sender.Message
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			slog.Warn("rejected oversized notification request", "limit_bytes", limit)
			writeJSON(w, http.StatusRequestEntityTooLarge, responsePayload{Error: "request body exceeds size limit"})
			return
		}
		slog.Warn("invalid notification request body", "error", err)
		writeJSON(w, http.StatusBadRequest, responsePayload{Error: "invalid request body: " + err.Error()})
		return
	}

	if strings.TrimSpace(msg.Subject) == "" &&
		strings.TrimSpace(msg.BodyText) == "" &&
		strings.TrimSpace(msg.BodyHTML) == "" {
		slog.Warn("rejected empty notification")
		writeJSON(w, http.StatusBadRequest, responsePayload{Error: "empty notification: subject or body is required"})
		return
	}

	if !msg.HasRecipients() {
		slog.Warn("notification rejected: missing smtp recipients", "subject", msg.Subject)
		writeJSON(w, http.StatusBadRequest, responsePayload{Error: router.ErrMissingSMTPRecipients.Error()})
		return
	}

	if attErr := s.validateAttachments(msg.Attachments); attErr != "" {
		slog.Warn("rejected oversized notification attachment", "subject", msg.Subject, "error", attErr)
		writeJSON(w, http.StatusRequestEntityTooLarge, responsePayload{Error: attErr})
		return
	}

	slog.Debug(
		"received notification request",
		"subject", msg.Subject,
		"to", msg.To,
		"cc", msg.CC,
		"bcc", msg.BCC,
		"reply_to", msg.ReplyTo,
		"has_text", msg.BodyText != "",
		"has_html", msg.BodyHTML != "",
		"attachments", len(msg.Attachments),
	)

	if s.router == nil {
		slog.Error("notification dispatch failed: router is not configured", "subject", msg.Subject)
		writeJSON(w, http.StatusBadGateway, responsePayload{Error: "dispatch failed"})
		return
	}

	dispatchCtx, cancel := context.WithTimeout(r.Context(), s.effectiveDispatchTimeout())
	defer cancel()

	if err := s.router.Dispatch(dispatchCtx, &msg); err != nil {
		slog.Error(
			"notification dispatch failed",
			"subject", msg.Subject,
			"timed_out", sender.IsTimeoutError(err),
		)
		slog.Debug("notification dispatch error detail", "subject", msg.Subject, "error", err)
		writeJSON(w, http.StatusBadGateway, responsePayload{Error: "dispatch failed"})
		return
	}

	slog.Debug("notification delivered", "subject", msg.Subject, "to", msg.To, "cc", msg.CC, "bcc", msg.BCC)
	writeJSON(w, http.StatusOK, responsePayload{Status: "delivered"})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		return
	}
}
