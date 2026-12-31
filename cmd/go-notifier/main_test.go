package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/ratelimit"
	"github.com/webstudiobond/go-notifier/internal/router"
)

const (
	smtpOnlyConfigJSON = `{"smtp":{"primary":{"host":"mail.example.com","port":587,"mail":"noreply@example.com","password":"primary-password"}}}`
	fullConfigJSON     = `{
  "smtp": {
    "primary": {"host": "mail.example.com", "port": 587, "mail": "noreply@example.com", "password": "primary-password"},
    "backup": {"host": "backup.example.org", "port": 465, "mail": "noreply@example.org", "password": "backup-password"}
  },
  "channels": {
    "tg-sales": {"type": "telegram", "bot_token": "700000001:FakeBotTokenForTestsOnly0000000001", "chat_id": "-1002003004005"},
    "matrix-ops": {"type": "matrix", "url": "https://matrix.example.com", "room_id": "!opsRoom:matrix.example.com", "access_token": "syt_fake_matrix_token"},
    "ntfy-orders": {"type": "ntfy", "url": "https://ntfy.example.org", "topic": "orders", "token": "tk_fake_orders"}
  },
  "routing": [
    {"emails": ["sales@example.com"], "default": {"channels": ["tg-sales", "matrix-ops", "ntfy-orders"]}}
  ]
}`
)

var (
	testExited   bool
	testExitCode int
)

func mockExit(code int) {
	testExited = true
	testExitCode = code
}

func mockServerClosedFactory(_ string, _ *config.Config, _ *router.Router, _ *ratelimit.Limiter) serverRunner {
	return &mockServer{listenErr: http.ErrServerClosed}
}

func mockRunDaemonSuccess(_, _ string) error {
	return nil
}

func mockRunDaemonError(_, _ string) error {
	return errors.New("simulated daemon error")
}

func mockUnexpectedDaemonRun(_, _ string) error {
	return errors.New("daemon must not start for invalid cli arguments")
}

func mockValidateSuccess(_ string) error {
	return nil
}

func mockValidateError(_ string) error {
	return errors.New("invalid config")
}

func mockHealthyCheck(_ context.Context, _ string) error {
	return nil
}

func mockFailingCheck(_ context.Context, _ string) error {
	return errors.New("socket unreachable")
}

var mockDialerInstance contextDialer

func mockNewDialer() contextDialer {
	return mockDialerInstance
}

func mockCloseErrHTTPClient(_ string) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       &errCloser{Reader: strings.NewReader(`{"status":"ok"}`)},
			}, nil
		}),
	}
}

type mockServer struct {
	listenHook   func()
	started      chan struct{}
	shutdownDone chan struct{}
	listenErr    error
	shutdownErr  error
}

func (m *mockServer) ListenAndServe(_ context.Context) error {
	if m.started != nil {
		close(m.started)
	}
	if m.listenHook != nil {
		m.listenHook()
	}
	if m.shutdownDone != nil {
		<-m.shutdownDone
	}
	return m.listenErr
}

func (m *mockServer) Shutdown(_ context.Context) error {
	if m.shutdownDone != nil {
		close(m.shutdownDone)
	}
	return m.shutdownErr
}

type mockDrainer struct {
	drainErr  error
	drainHook func()
	drained   bool
}

func (m *mockDrainer) Drain(_ context.Context) error {
	m.drained = true
	if m.drainHook != nil {
		m.drainHook()
	}
	return m.drainErr
}

func newSignalTriggeredServer(cancel context.CancelFunc) serverRunner {
	return &mockServer{
		started:      make(chan struct{}),
		shutdownDone: make(chan struct{}),
		listenHook:   cancel,
		listenErr:    http.ErrServerClosed,
	}
}

func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notifier_config")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod config file: %v", err)
	}
	return path
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	os.Stdout = w

	outC := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		if _, copyErr := io.Copy(&buf, r); copyErr != nil {
			t.Errorf("io.Copy failed: %v", copyErr)
		}
		outC <- buf.String()
	}()

	fn()

	if closeErr := w.Close(); closeErr != nil {
		t.Errorf("w.Close failed: %v", closeErr)
	}
	os.Stdout = oldStdout
	return <-outC
}

func TestMain(t *testing.T) {
	origArgs := os.Args
	origExit := osExit
	origRun := runDaemon
	origHealth := healthcheck
	origValidate := validateConfig
	t.Cleanup(func() {
		os.Args = origArgs
		osExit = origExit
		runDaemon = origRun
		healthcheck = origHealth
		validateConfig = origValidate
	})

	tests := []struct {
		runFunc         func(string, string) error
		checkFunc       func(context.Context, string) error
		name            string
		wantLog         string
		args            []string
		wantCode        int
		wantExited      bool
		wantInvalidArgs bool
	}{
		{
			name:       "daemon success does not call exit",
			runFunc:    mockRunDaemonSuccess,
			wantExited: false,
		},
		{
			name:       "daemon error exits with code 1",
			runFunc:    mockRunDaemonError,
			wantExited: true,
			wantCode:   1,
			wantLog:    "daemon terminated with error",
		},
		{
			name:       "healthcheck success exits with code 0",
			args:       []string{"healthcheck"},
			checkFunc:  mockHealthyCheck,
			wantExited: true,
			wantCode:   0,
		},
		{
			name:       "healthcheck failure exits with code 1",
			args:       []string{"--healthcheck"},
			checkFunc:  mockFailingCheck,
			wantExited: true,
			wantCode:   1,
			wantLog:    "healthcheck failed",
		},
		{
			name:            "unknown command exits with code 1 without starting daemon",
			args:            []string{"validte"},
			runFunc:         mockUnexpectedDaemonRun,
			wantExited:      true,
			wantCode:        1,
			wantInvalidArgs: true,
		},
		{
			name:            "flag form validate is rejected",
			args:            []string{"--validate"},
			runFunc:         mockUnexpectedDaemonRun,
			wantExited:      true,
			wantCode:        1,
			wantInvalidArgs: true,
		},
		{
			name:            "extra arguments are rejected",
			args:            []string{"status", "extra"},
			runFunc:         mockUnexpectedDaemonRun,
			wantExited:      true,
			wantCode:        1,
			wantInvalidArgs: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testExited = false
			testExitCode = -1
			osExit = mockExit
			os.Args = append([]string{"go-notifier"}, tt.args...)
			runDaemon = tt.runFunc
			healthcheck = tt.checkFunc
			validateConfig = nil
			t.Setenv("NOTIFY_LOG_LEVEL", "debug")

			out := captureStdout(t, main)

			if testExited != tt.wantExited {
				t.Fatalf("exited = %v, want %v (out=%s)", testExited, tt.wantExited, out)
			}
			if tt.wantExited && testExitCode != tt.wantCode {
				t.Fatalf("exit code = %d, want %d", testExitCode, tt.wantCode)
			}
			wantLog := tt.wantLog
			if tt.wantInvalidArgs {
				wantLog = "invalid command-line arguments"
			}
			if wantLog != "" && !strings.Contains(out, wantLog) {
				t.Fatalf("expected log %q, got %s", wantLog, out)
			}
		})
	}
}

func TestMain_Validate(t *testing.T) {
	origArgs := os.Args
	origExit := osExit
	origValidate := validateConfig
	t.Cleanup(func() {
		os.Args = origArgs
		osExit = origExit
		validateConfig = origValidate
	})

	tests := []struct {
		validateFunc func(string) error
		name         string
		wantLog      string
		wantCode     int
	}{
		{
			name:         "validate success exits with code 0",
			validateFunc: mockValidateSuccess,
			wantCode:     0,
		},
		{
			name:         "validate failure exits with code 1",
			validateFunc: mockValidateError,
			wantCode:     1,
			wantLog:      "configuration validation failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testExited = false
			testExitCode = -1
			osExit = mockExit
			os.Args = []string{"go-notifier", "validate"}
			validateConfig = tt.validateFunc
			t.Setenv("NOTIFY_LOG_LEVEL", "debug")

			out := captureStdout(t, main)

			if !testExited {
				t.Fatalf("expected exit call (out=%s)", out)
			}
			if testExitCode != tt.wantCode {
				t.Fatalf("exit code = %d, want %d", testExitCode, tt.wantCode)
			}
			if tt.wantLog != "" && !strings.Contains(out, tt.wantLog) {
				t.Fatalf("expected log %q, got %s", tt.wantLog, out)
			}
		})
	}
}

func TestDefaultValidate(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "missing_config")
	invalidPath := writeConfigFile(t, `{invalid json}`)
	smtpOnlyPath := writeConfigFile(t, smtpOnlyConfigJSON)
	fullPath := writeConfigFile(t, fullConfigJSON)

	tests := []struct {
		name       string
		configPath string
		wantLogs   []string
		forbidden  []string
		wantErr    bool
	}{
		{name: "missing config returns load error", configPath: missingPath, wantErr: true},
		{name: "invalid json returns load error", configPath: invalidPath, wantErr: true},
		{
			name:       "smtp only config validates cleanly without secrets",
			configPath: smtpOnlyPath,
			wantLogs:   []string{`"msg":"configuration is valid"`, `"smtp_backup_enabled":false`},
			forbidden:  []string{"primary-password", "mail.example.com", "noreply@example.com"},
		},
		{
			name:       "full config validates cleanly without secrets",
			configPath: fullPath,
			wantLogs: []string{
				`"msg":"configuration is valid"`,
				`"smtp_backup_enabled":true`,
				`"channels_count":3`,
				`"routing_groups_count":1`,
			},
			forbidden: []string{
				"primary-password",
				"backup-password",
				"FakeBotTokenForTestsOnly",
				"syt_fake_matrix_token",
				"tk_fake_orders",
				"sales@example.com",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			prevLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(prevLogger) })

			err := defaultValidate(tt.configPath)
			if (err != nil) != tt.wantErr {
				t.Fatalf("defaultValidate() error = %v, wantErr = %v", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), "load configuration") {
				t.Fatalf("expected load configuration error, got %v", err)
			}
			output := buf.String()
			for _, want := range tt.wantLogs {
				if !strings.Contains(output, want) {
					t.Errorf("expected log %q in %s", want, output)
				}
			}
			for _, secret := range tt.forbidden {
				if strings.Contains(output, secret) {
					t.Errorf("log output leaked secret %q: %s", secret, output)
				}
			}
		})
	}
}

func TestDefaultRun(t *testing.T) {
	origNewServer := newServer
	t.Cleanup(func() { newServer = origNewServer })

	missingPath := filepath.Join(t.TempDir(), "missing_config")
	invalidPath := writeConfigFile(t, `{invalid json}`)
	smtpOnlyPath := writeConfigFile(t, smtpOnlyConfigJSON)
	fullPath := writeConfigFile(t, fullConfigJSON)

	tests := []struct {
		name       string
		configPath string
		wantLog    string
		wantErr    bool
	}{
		{name: "missing config returns load error", configPath: missingPath, wantErr: true},
		{name: "invalid json returns load error", configPath: invalidPath, wantErr: true},
		{name: "smtp only config starts cleanly", configPath: smtpOnlyPath, wantLog: `"failover_enabled":false`},
		{name: "full config with all channel types starts cleanly", configPath: fullPath, wantLog: `"failover_enabled":true`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			newServer = mockServerClosedFactory
			sockPath := filepath.Join(t.TempDir(), "notify.sock")

			var buf bytes.Buffer
			prevLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(prevLogger) })

			err := defaultRun(tt.configPath, sockPath)
			if (err != nil) != tt.wantErr {
				t.Fatalf("defaultRun() error = %v, wantErr = %v", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), "load configuration") {
				t.Fatalf("expected load configuration error, got %v", err)
			}
			if tt.wantLog != "" && !strings.Contains(buf.String(), tt.wantLog) {
				t.Fatalf("expected log %q, got %s", tt.wantLog, buf.String())
			}
		})
	}
}

func TestBuildChannelSenders(t *testing.T) {
	entries := []struct {
		name string
		cfg  config.ChannelConfig
	}{
		{
			name: "tg-main",
			cfg: config.ChannelConfig{
				Type:     config.ChannelTypeTelegram,
				Telegram: config.TelegramConfig{BotToken: "100000001:FakeTokenForTest000000000000000001", ChatID: "-1001"},
			},
		},
		{
			name: "matrix-main",
			cfg: config.ChannelConfig{
				Type:   config.ChannelTypeMatrix,
				Matrix: config.MatrixConfig{URL: "https://matrix.example.com", RoomID: "!room:example.com", AccessToken: "tok"},
			},
		},
		{
			name: "ntfy-main",
			cfg: config.ChannelConfig{
				Type: config.ChannelTypeNtfy,
				Ntfy: config.NtfyConfig{URL: "https://ntfy.example.org", Topic: "alerts", Token: "tok"},
			},
		},
	}

	channels := make(map[string]config.ChannelConfig, len(entries)+1)
	for _, entry := range entries {
		entry.cfg.Name = entry.name
		channels[entry.name] = entry.cfg
	}
	channels["unknown-ch"] = config.ChannelConfig{Name: "unknown-ch", Type: "unsupported"}

	cfg := &config.Config{
		SiteName: "Example Site",
		Channels: channels,
	}

	senders := buildChannelSenders(cfg)
	if len(senders) != len(entries) {
		t.Fatalf("expected %d senders, got %d", len(entries), len(senders))
	}
	for _, entry := range entries {
		if senders[entry.name] == nil {
			t.Errorf("expected sender for %q", entry.name)
			continue
		}
		if got := senders[entry.name].Name(); got != entry.name {
			t.Errorf("sender[%q].Name() = %q, want %q", entry.name, got, entry.name)
		}
	}
	if _, exists := senders["unknown-ch"]; exists {
		t.Errorf("expected unsupported channel type to be skipped")
	}
}

func TestRunServer(t *testing.T) {
	tests := []struct {
		ctxBuilder func() (context.Context, context.CancelFunc)
		srvBuilder func(cancel context.CancelFunc) serverRunner
		drainErr   error
		name       string
		socketPath string
		siteName   string
		errSubstr  string
		wantErr    bool
		wantDrain  bool
		nilDrainer bool
	}{
		{
			name:       "clean stop with ErrServerClosed",
			socketPath: "/tmp/notify1.sock",
			siteName:   "Alpha Site",
			ctxBuilder: func() (context.Context, context.CancelFunc) { return context.Background(), func() {} },
			srvBuilder: func(context.CancelFunc) serverRunner { return &mockServer{listenErr: http.ErrServerClosed} },
		},
		{
			name:       "clean stop with nil error",
			socketPath: "/tmp/notify2.sock",
			siteName:   "Beta Site",
			ctxBuilder: func() (context.Context, context.CancelFunc) { return context.Background(), func() {} },
			srvBuilder: func(context.CancelFunc) serverRunner { return &mockServer{} },
		},
		{
			name:       "listen failure returns fatal error",
			socketPath: "/tmp/notify3.sock",
			siteName:   "Gamma Site",
			ctxBuilder: func() (context.Context, context.CancelFunc) { return context.Background(), func() {} },
			srvBuilder: func(context.CancelFunc) serverRunner {
				return &mockServer{listenErr: errors.New("socket bind failed")}
			},
			wantErr:   true,
			errSubstr: "server fatal error",
		},
		{
			name:       "signal cancellation triggers graceful shutdown success",
			socketPath: "/tmp/notify4.sock",
			siteName:   "Delta Site",
			ctxBuilder: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
			srvBuilder: newSignalTriggeredServer,
			wantDrain:  true,
		},
		{
			name:       "graceful shutdown failure returns error",
			socketPath: "/tmp/notify5.sock",
			siteName:   "Epsilon Site",
			ctxBuilder: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
			srvBuilder: func(cancel context.CancelFunc) serverRunner {
				return &mockServer{
					started:      make(chan struct{}),
					shutdownDone: make(chan struct{}),
					listenHook:   cancel,
					listenErr:    http.ErrServerClosed,
					shutdownErr:  errors.New("timeout reached"),
				}
			},
			wantErr:   true,
			errSubstr: "graceful shutdown failed",
			wantDrain: true,
		},
		{
			name:       "drain deadline exceeded is not fatal",
			socketPath: "/tmp/notify6.sock",
			siteName:   "Zeta Site",
			ctxBuilder: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
			srvBuilder: newSignalTriggeredServer,
			drainErr:   context.DeadlineExceeded,
			wantDrain:  true,
		},
		{
			name:       "nil drainer skips draining",
			socketPath: "/tmp/notify7.sock",
			siteName:   "Eta Site",
			ctxBuilder: func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) },
			srvBuilder: newSignalTriggeredServer,
			nilDrainer: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := tt.ctxBuilder()
			defer cancel()

			d := &mockDrainer{drainErr: tt.drainErr}
			var active drainer = d
			if tt.nilDrainer {
				active = nil
			}

			err := runServer(ctx, tt.srvBuilder(cancel), active, tt.socketPath, tt.siteName)
			if (err != nil) != tt.wantErr {
				t.Fatalf("runServer() error = %v, wantErr = %v", err, tt.wantErr)
			}
			if tt.errSubstr != "" && (err == nil || !strings.Contains(err.Error(), tt.errSubstr)) {
				t.Fatalf("expected error containing %q, got %v", tt.errSubstr, err)
			}
			if d.drained != tt.wantDrain {
				t.Fatalf("drained = %v, want %v", d.drained, tt.wantDrain)
			}
		})
	}
}

func TestRunServer_DrainsAfterShutdownCompletes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runner := newSignalTriggeredServer(cancel)
	srv, ok := runner.(*mockServer)
	if !ok {
		t.Fatalf("expected *mockServer, got %T", runner)
	}
	d := &mockDrainer{}
	d.drainHook = func() {
		select {
		case <-srv.shutdownDone:
		default:
			t.Error("drain started before the HTTP server finished shutting down")
		}
	}

	if err := runServer(ctx, srv, d, "/tmp/notify-drain.sock", "Drain Site"); err != nil {
		t.Fatalf("runServer() error = %v", err)
	}
	if !d.drained {
		t.Fatal("expected drain to run after shutdown")
	}
}

func TestDefaultFactories(t *testing.T) {
	cfg := &config.Config{SiteName: "Zeta Site"}
	r := router.NewRouter(cfg, nil, nil)
	limiter := ratelimit.NewLimiter(10, 5)
	if srv := defaultNewServer(config.DefaultSocketPath, cfg, r, limiter); srv == nil {
		t.Fatal("expected non-nil server")
	}
	if d := defaultDialer(); d == nil {
		t.Fatal("expected non-nil default dialer")
	}
	if client := defaultNewHTTPClient(config.DefaultSocketPath); client == nil {
		t.Fatal("expected non-nil http client")
	}
}

func TestIsHealthcheckArg(t *testing.T) {
	tests := []struct {
		arg  string
		want bool
	}{
		{arg: "healthcheck", want: true},
		{arg: "-healthcheck", want: true},
		{arg: "--healthcheck", want: true},
		{arg: "status", want: false},
		{arg: "--help", want: false},
		{arg: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.arg, func(t *testing.T) {
			if got := isHealthcheckArg(tt.arg); got != tt.want {
				t.Fatalf("isHealthcheckArg(%q) = %v, want %v", tt.arg, got, tt.want)
			}
		})
	}
}

type mockPipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newMockPipeListener() *mockPipeListener {
	return &mockPipeListener{
		conns:  make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
}

func (m *mockPipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-m.conns:
		return conn, nil
	case <-m.closed:
		return nil, net.ErrClosed
	}
}

func (m *mockPipeListener) Close() error {
	m.once.Do(func() {
		close(m.closed)
	})
	return nil
}

func (m *mockPipeListener) Addr() net.Addr {
	return &net.UnixAddr{Name: "pipe", Net: "unix"}
}

func (m *mockPipeListener) Dial() (net.Conn, error) {
	select {
	case <-m.closed:
		return nil, net.ErrClosed
	default:
	}
	serverConn, clientConn := net.Pipe()
	m.conns <- serverConn
	return clientConn, nil
}

func (m *mockPipeListener) DialContext(_ context.Context, _ string) (net.Conn, error) {
	return m.Dial()
}

func startMockHealthServer(t *testing.T, statusCode int) (listener *mockPipeListener, cleanup func()) {
	t.Helper()
	listener = newMockPipeListener()
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(statusCode)
		}),
		ReadHeaderTimeout: time.Second,
	}
	go func() {
		if sErr := server.Serve(listener); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			t.Errorf("serve error: %v", sErr)
		}
	}()
	cleanup = func() {
		if cErr := server.Close(); cErr != nil && !errors.Is(cErr, http.ErrServerClosed) {
			t.Errorf("server close error: %v", cErr)
		}
		if lErr := listener.Close(); lErr != nil && !errors.Is(lErr, net.ErrClosed) {
			t.Errorf("listener close error: %v", lErr)
		}
	}
	return listener, cleanup
}

type mockContextDialer struct {
	conn net.Conn
	err  error
}

func (m *mockContextDialer) DialContext(_ context.Context, _, _ string) (net.Conn, error) {
	return m.conn, m.err
}

type errCloser struct {
	io.Reader
}

func (e *errCloser) Close() error {
	return errors.New("simulated body close error")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestDefaultDialContext(t *testing.T) {
	origDialer := newDialer
	t.Cleanup(func() {
		newDialer = origDialer
		mockDialerInstance = nil
	})

	serverConn, clientConn := net.Pipe()
	t.Cleanup(func() {
		if cErr := serverConn.Close(); cErr != nil {
			t.Errorf("close server conn: %v", cErr)
		}
	})

	tests := []struct {
		conn      net.Conn
		dialErr   error
		name      string
		errSubstr string
		wantErr   bool
	}{
		{name: "successful dial returns connection", conn: clientConn},
		{name: "failed dial returns wrapped error", dialErr: errors.New("socket unreachable"), errSubstr: "dial unix socket", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockDialerInstance = &mockContextDialer{conn: tt.conn, err: tt.dialErr}
			newDialer = mockNewDialer

			conn, err := defaultDialContext(context.Background(), config.DefaultSocketPath)
			if (err != nil) != tt.wantErr {
				t.Fatalf("defaultDialContext() error = %v, wantErr = %v", err, tt.wantErr)
			}
			if tt.errSubstr != "" && (err == nil || !strings.Contains(err.Error(), tt.errSubstr)) {
				t.Fatalf("expected error containing %q, got %v", tt.errSubstr, err)
			}
			if conn != nil {
				if cErr := conn.Close(); cErr != nil {
					t.Errorf("close conn: %v", cErr)
				}
			}
		})
	}
}

func TestDefaultHealthcheck(t *testing.T) {
	origDialer := socketDialer
	origHTTPClient := newHTTPClient
	t.Cleanup(func() {
		socketDialer = origDialer
		newHTTPClient = origHTTPClient
	})

	tests := []struct {
		name        string
		errSubstr   string
		handlerCode int
		closeErr    bool
		wantErr     bool
	}{
		{name: "healthy server returns nil", handlerCode: http.StatusOK},
		{name: "unhealthy server returns error", handlerCode: http.StatusServiceUnavailable, errSubstr: "healthcheck unhealthy status code", wantErr: true},
		{name: "close error returns wrapped error", handlerCode: http.StatusOK, closeErr: true, errSubstr: "close healthcheck response", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.closeErr {
				newHTTPClient = mockCloseErrHTTPClient
			} else {
				newHTTPClient = defaultNewHTTPClient
				listener, cleanup := startMockHealthServer(t, tt.handlerCode)
				defer cleanup()
				socketDialer = listener.DialContext
			}

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			err := defaultHealthcheck(ctx, config.DefaultSocketPath)
			if (err != nil) != tt.wantErr {
				t.Fatalf("defaultHealthcheck() error = %v, wantErr = %v", err, tt.wantErr)
			}
			if tt.errSubstr != "" && (err == nil || !strings.Contains(err.Error(), tt.errSubstr)) {
				t.Fatalf("expected error containing %q, got %v", tt.errSubstr, err)
			}
		})
	}

	t.Run("nil context returns request creation error", func(t *testing.T) {
		var nilCtx context.Context
		err := defaultHealthcheck(nilCtx, config.DefaultSocketPath)
		if err == nil || !strings.Contains(err.Error(), "create healthcheck request") {
			t.Fatalf("expected create healthcheck request error, got %v", err)
		}
	})
}

func TestDefaultHealthcheck_InvalidSocket(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	err := defaultHealthcheck(ctx, filepath.Join(t.TempDir(), "nonexistent.sock"))
	if err == nil || !strings.Contains(err.Error(), "healthcheck probe failed") {
		t.Fatalf("expected probe failure, got %v", err)
	}
}
