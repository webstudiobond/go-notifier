package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/router"
	"github.com/webstudiobond/go-notifier/internal/sender"
)

type mockSender struct {
	sendFunc func(context.Context, *sender.Message, bool) error
	err      error
	name     string
	received []*sender.Message
	mu       sync.Mutex
}

func newMockSender(name string, err error) *mockSender {
	return &mockSender{name: name, err: err}
}

func (m *mockSender) Name() string {
	return m.name
}

func (m *mockSender) Send(ctx context.Context, msg *sender.Message, sendAttachments bool) error {
	m.mu.Lock()
	m.received = append(m.received, msg)
	fn := m.sendFunc
	err := m.err
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, msg, sendAttachments)
	}
	return err
}

func (m *mockSender) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.received)
}

func (m *mockSender) message(index int) *sender.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.received[index]
}

func testConfig(maxMB int, routing ...config.RouteGroup) *config.Config {
	return &config.Config{MaxAttachmentSizeMB: maxMB, Routing: routing}
}

func channelRouting(channel string, emails ...string) []config.RouteGroup {
	return []config.RouteGroup{{Emails: emails, Default: &config.DeliveryTarget{Channels: []string{channel}}}}
}

func postNotify(s *Server, endpoint, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, endpoint, strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func get(s *Server, endpoint string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, http.NoBody)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder) responsePayload {
	t.Helper()
	var payload responsePayload
	if err := json.NewDecoder(rec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return payload
}

func captureLogs(t *testing.T, level slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

func logLine(output, marker string) string {
	for line := range strings.SplitSeq(strings.TrimSpace(output), "\n") {
		if strings.Contains(line, marker) {
			return line
		}
	}
	return ""
}

func drainRouter(t *testing.T, r *router.Router) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	return r.Drain(ctx)
}

func socketPathForTest(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(".", name)
	t.Cleanup(func() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Logf("cleanup socket error: %v", err)
		}
	})
	return path
}

type memoryListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newMemoryListener() *memoryListener {
	return &memoryListener{
		conns:  make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
}

func (m *memoryListener) Accept() (net.Conn, error) {
	select {
	case conn := <-m.conns:
		return conn, nil
	case <-m.closed:
		return nil, net.ErrClosed
	}
}

func (m *memoryListener) Close() error {
	m.once.Do(func() {
		close(m.closed)
	})
	return nil
}

func (m *memoryListener) Addr() net.Addr {
	return &net.UnixAddr{Name: "memory", Net: "unix"}
}

func (m *memoryListener) Dial() (net.Conn, error) {
	select {
	case <-m.closed:
		return nil, net.ErrClosed
	default:
	}
	serverConn, clientConn := net.Pipe()
	m.conns <- serverConn
	return clientConn, nil
}

func (m *memoryListener) DialContext(context.Context, string, string) (net.Conn, error) {
	return m.Dial()
}

type failingAcceptListener struct {
	net.Listener
}

func (f *failingAcceptListener) Accept() (net.Conn, error) {
	return nil, errors.New("simulated accept error")
}

func (f *failingAcceptListener) Close() error {
	return nil
}

func (f *failingAcceptListener) Addr() net.Addr {
	return &net.UnixAddr{Name: "failing", Net: "unix"}
}

type failingCloseListener struct {
	net.Listener
}

func (f *failingCloseListener) Close() error {
	return errors.New("simulated listener close error")
}

type closeTrackingListener struct {
	net.Listener
	closed bool
}

func (c *closeTrackingListener) Close() error {
	c.closed = true
	return nil
}

type failingResponseWriter struct {
	header http.Header
}

func (f *failingResponseWriter) Header() http.Header {
	if f.header == nil {
		f.header = make(http.Header)
	}
	return f.header
}

func (f *failingResponseWriter) WriteHeader(_ int) {}

func (f *failingResponseWriter) Write(_ []byte) (int, error) {
	return 0, errors.New("simulated write error")
}

func mockFailingChmod(_ string, _ os.FileMode) error {
	return errors.New("simulated chmod error")
}

func mockFailingListen(_ context.Context, _ string) (net.Listener, error) {
	return nil, errors.New("simulated listen error")
}

func mockListenerWithFailingClose(_ context.Context, _ string) (net.Listener, error) {
	return &failingCloseListener{}, nil
}

func listenReturning(ln net.Listener) func(context.Context, string) (net.Listener, error) {
	return func(context.Context, string) (net.Listener, error) {
		return ln, nil
	}
}

func startActiveServer(t *testing.T, srv *Server) func() {
	t.Helper()
	memLn := newMemoryListener()
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- srv.Serve(memLn)
	}()

	clientConn, err := memLn.Dial()
	if err != nil {
		t.Fatalf("dial failed: %v", err)
	}
	if _, err = clientConn.Write([]byte("POST /notify HTTP/1.1\r\nHost: unix\r\nContent-Length: 100\r\n\r\n")); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	time.Sleep(10 * time.Millisecond)

	return func() {
		if err := clientConn.Close(); err != nil {
			t.Logf("close clientConn: %v", err)
		}
		if err := memLn.Close(); err != nil {
			t.Logf("close memLn: %v", err)
		}
		if err := <-serverErr; err != nil {
			t.Logf("server returned error: %v", err)
		}
	}
}

func assertEqual[T comparable](t *testing.T, name string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}
