// Package main provides the entrypoint for the wp-notify daemon.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/webstudiobond/go-notifier/internal/config"
	"github.com/webstudiobond/go-notifier/internal/ratelimit"
	"github.com/webstudiobond/go-notifier/internal/router"
	"github.com/webstudiobond/go-notifier/internal/sender"
	"github.com/webstudiobond/go-notifier/internal/server"
)

const (
	healthcheckTimeout = 3 * time.Second
	shutdownTimeout    = 5 * time.Second
	drainTimeout       = 3 * time.Second
)

// Version indicates the binary build version injected via linker flags.
var Version = "dev"

type serverRunner interface {
	ListenAndServe(ctx context.Context) error
	Shutdown(ctx context.Context) error
}

type drainer interface {
	Drain(ctx context.Context) error
}

func defaultNewServer(socketPath string, cfg *config.Config, r *router.Router, limiter *ratelimit.Limiter) serverRunner {
	return server.NewServer(socketPath, cfg, r, limiter)
}

type contextDialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

func defaultDialer() contextDialer {
	return &net.Dialer{}
}

func defaultDialContext(ctx context.Context, socketPath string) (net.Conn, error) {
	dialer := newDialer()
	conn, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("dial unix socket %s: %w", socketPath, err)
	}
	return conn, nil
}

func defaultNewHTTPClient(socketPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return socketDialer(ctx, socketPath)
			},
		},
		Timeout: healthcheckTimeout,
	}
}

func defaultHealthcheck(ctx context.Context, socketPath string) error {
	client := newHTTPClient(socketPath)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/healthz", http.NoBody)
	if err != nil {
		return fmt.Errorf("create healthcheck request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("healthcheck probe failed: %w", err)
	}

	closeErr := resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck unhealthy status code: %d", resp.StatusCode)
	}

	if closeErr != nil {
		return fmt.Errorf("close healthcheck response: %w", closeErr)
	}

	return nil
}

func isHealthcheckArg(arg string) bool {
	return arg == "healthcheck" || arg == "-healthcheck" || arg == "--healthcheck"
}

var (
	newServer      = defaultNewServer
	runDaemon      = defaultRun
	validateConfig = defaultValidate
	newDialer      = defaultDialer
	socketDialer   = defaultDialContext
	newHTTPClient  = defaultNewHTTPClient
	healthcheck    = defaultHealthcheck
	osExit         = os.Exit
)

func runCommand(args []string) int {
	if len(args) == 1 {
		switch {
		case isHealthcheckArg(args[0]):
			ctx, cancel := context.WithTimeout(context.Background(), healthcheckTimeout)
			defer cancel()
			if err := healthcheck(ctx, config.DefaultSocketPath); err != nil {
				slog.Error("healthcheck failed", "error", err)
				return 1
			}
			return 0
		case args[0] == "validate":
			if err := validateConfig(config.DefaultConfigPath); err != nil {
				slog.Error("configuration validation failed", "error", err)
				return 1
			}
			return 0
		}
	}
	slog.Error("invalid command-line arguments", "usage", "go-notifier [healthcheck|validate]")
	return 1
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: config.ParseLogLevel(os.Getenv("NOTIFY_LOG_LEVEL")),
	}))
	slog.SetDefault(logger)

	if len(os.Args) > 1 {
		osExit(runCommand(os.Args[1:]))
		return
	}

	if err := runDaemon(config.DefaultConfigPath, config.DefaultSocketPath); err != nil {
		slog.Error("daemon terminated with error", "error", err)
		osExit(1)
	}
}

func logConfigSummary(message string, cfg *config.Config) {
	slog.Info(
		message,
		"site_name", cfg.SiteName,
		"log_level", cfg.LogLevel,
		"smtp_backup_enabled", cfg.SMTP.Backup != nil,
		"channels_count", len(cfg.Channels),
		"routing_groups_count", len(cfg.Routing),
	)
}

func defaultValidate(configPath string) error {
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	logConfigSummary("configuration is valid", cfg)
	return nil
}

func buildChannelSenders(cfg *config.Config) map[string]sender.Sender {
	channels := make(map[string]sender.Sender, len(cfg.Channels))
	for _, name := range slices.Sorted(maps.Keys(cfg.Channels)) {
		ch := cfg.Channels[name]
		switch ch.Type {
		case config.ChannelTypeTelegram:
			channels[name] = sender.NewTelegramSender(name, ch.Telegram.BotToken, ch.Telegram.ChatID, cfg.SiteName)
		case config.ChannelTypeMatrix:
			channels[name] = sender.NewMatrixSender(name, ch.Matrix.URL, ch.Matrix.RoomID, ch.Matrix.AccessToken, cfg.SiteName)
		case config.ChannelTypeNtfy:
			channels[name] = sender.NewNtfySender(name, ch.Ntfy.URL, ch.Ntfy.Topic, ch.Ntfy.Token, cfg.SiteName)
		default:
			continue
		}
		slog.Info("messenger channel enabled", "channel", name, "type", ch.Type)
	}
	return channels
}

func defaultRun(configPath, socketPath string) error {
	slog.Info("starting wp-notify daemon", "version", Version)
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	logConfigSummary("configuration loaded", cfg)

	var smtpSender sender.Sender = sender.NewSMTPSender(&cfg.SMTP.Primary, cfg.SiteName)
	if cfg.SMTP.Backup != nil {
		backupSender := sender.NewSMTPSender(cfg.SMTP.Backup, cfg.SiteName)
		smtpSender = sender.NewFailoverSMTPSender(smtpSender, backupSender)
	}
	slog.Info("smtp sender enabled", "failover_enabled", cfg.SMTP.Backup != nil)

	channels := buildChannelSenders(cfg)
	limiter := ratelimit.NewLimiter(cfg.RateLimitPerMinute, cfg.BurstLimit)
	r := router.NewRouter(cfg, smtpSender, channels)
	srv := newServer(socketPath, cfg, r, limiter)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runServer(ctx, srv, r, socketPath, cfg.SiteName)
}

func runServer(ctx context.Context, srv serverRunner, d drainer, socketPath, siteName string) error {
	serverErr := make(chan error, 1)
	go func() {
		slog.Info("starting wp-notify daemon", "socket", socketPath, "site", siteName)
		serverErr <- srv.ListenAndServe(ctx)
	}()

	select {
	case sErr := <-serverErr:
		if sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			return fmt.Errorf("server fatal error: %w", sErr)
		}
		return nil
	case <-ctx.Done():
		return shutdownDaemon(ctx, srv, d)
	}
}

func shutdownDaemon(ctx context.Context, srv serverRunner, d drainer) error {
	slog.Info("shutting down wp-notify daemon")

	shutdownCtx, cancelShutdown := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	sErr := srv.Shutdown(shutdownCtx)
	cancelShutdown()

	if d != nil {
		drainCtx, cancelDrain := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
		dErr := d.Drain(drainCtx)
		cancelDrain()
		if dErr != nil {
			slog.Debug("messenger drain detail", "error", dErr)
		}
	}

	if sErr != nil {
		return fmt.Errorf("graceful shutdown failed: %w", sErr)
	}
	slog.Info("wp-notify daemon stopped successfully")
	return nil
}
