package config

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func renderLogValue(t *testing.T, value slog.LogValuer) string {
	t.Helper()
	var buf bytes.Buffer
	record := slog.NewRecord(time.Time{}, slog.LevelInfo, "configuration", 0)
	record.AddAttrs(slog.Any("config", value))
	if err := slog.NewJSONHandler(&buf, nil).Handle(context.Background(), record); err != nil {
		t.Fatalf("render log value: %v", err)
	}
	return buf.String()
}

func TestLoadConfig_FullConfig(t *testing.T) {
	clearManagedEnv(t)

	cfg, err := loadConfig(t, validConfigJSON)
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}

	assertEqual(t, "SiteName", cfg.SiteName, "WordPress Site")
	assertEqual(t, "LogLevel", cfg.LogLevel, "info")
	assertEqual(t, "MaxAttachmentSizeMB", cfg.MaxAttachmentSizeMB, 10)
	assertEqual(t, "RateLimitPerMinute", cfg.RateLimitPerMinute, 10)
	assertEqual(t, "BurstLimit", cfg.BurstLimit, 5)

	primary := cfg.SMTP.Primary
	assertEqual(t, "Primary.Host", primary.Host, "mail.example.com")
	assertEqual(t, "Primary.Port", primary.Port, 587)
	assertEqual(t, "Primary.Mail", primary.Mail, "noreply@example.com")
	assertEqual(t, "Primary.Password", primary.Password, " primary-secret-1 ")
	assertEqual(t, "Primary.FromName", primary.FromName, "")

	if cfg.SMTP.Backup == nil {
		t.Fatal("expected backup SMTP account")
	}
	assertEqual(t, "Backup.Host", cfg.SMTP.Backup.Host, "2001:db8::10")
	assertEqual(t, "Backup.Port", cfg.SMTP.Backup.Port, 465)

	if len(cfg.Channels) != 4 {
		t.Fatalf("expected 4 channels, got %d", len(cfg.Channels))
	}
	telegram := cfg.Channels["tg-sales"]
	assertEqual(t, "Telegram.Type", telegram.Type, ChannelTypeTelegram)
	assertEqual(t, "Telegram.BotToken", telegram.Telegram.BotToken, "700000001:FakeBotTokenForTestsOnly0000000001")
	assertEqual(t, "Telegram.ChatID", telegram.Telegram.ChatID, "-1002003004005")
	assertEqual(t, "Telegram.Matrix.URL", telegram.Matrix.URL, "")

	matrix := cfg.Channels["matrix-marketing"]
	assertEqual(t, "Matrix.Type", matrix.Type, ChannelTypeMatrix)
	assertEqual(t, "Matrix.RoomID", matrix.Matrix.RoomID, "!marketingRoom:matrix.example.com")
	assertEqual(t, "Matrix.AllowInsecureHTTP", matrix.Matrix.AllowInsecureHTTP, false)

	orders := cfg.Channels["ntfy-orders"]
	assertEqual(t, "Ntfy.Type", orders.Type, ChannelTypeNtfy)
	assertEqual(t, "Ntfy.URL", orders.Ntfy.URL, "https://ntfy.example.org/")
	assertEqual(t, "Ntfy.Token", orders.Ntfy.Token, "tk_fake_orders")

	internal := cfg.Channels["ntfy-internal"]
	assertEqual(t, "Internal.AllowInsecureHTTP", internal.Ntfy.AllowInsecureHTTP, true)

	if len(cfg.Routing) != 3 {
		t.Fatalf("expected 3 routing groups, got %d", len(cfg.Routing))
	}
	sales := cfg.Routing[0]
	if !slices.Equal(sales.Emails, []string{"sales@example.com", "orders@example.com"}) {
		t.Errorf("unexpected normalized emails: %v", sales.Emails)
	}
	if len(sales.Rules) != 2 {
		t.Fatalf("expected 2 rules in the first group, got %d", len(sales.Rules))
	}
	assertEqual(t, "Rule[0].Pattern", sales.Rules[0].MatchRegex.String(), "(?i)new order")
	assertEqual(t, "Rule[0].Match", sales.Rules[0].MatchRegex.MatchString("New Order #12"), true)
	assertEqual(t, "Rule[0].Attachments", sales.Rules[0].Attachments, false)
	if !slices.Equal(sales.Rules[0].Channels, []string{"ntfy-orders", "tg-sales"}) {
		t.Errorf("unexpected rule channels: %v", sales.Rules[0].Channels)
	}
	assertEqual(t, "Rule[1].Attachments", sales.Rules[1].Attachments, true)
	if sales.Default == nil || !slices.Equal(sales.Default.Channels, []string{"ntfy-orders"}) {
		t.Errorf("unexpected default target: %+v", sales.Default)
	}
	assertEqual(t, "Default.Attachments", sales.Default.Attachments, false)

	marketing := cfg.Routing[1]
	assertEqual(t, "Marketing.Rule[0].Attachments", marketing.Rules[0].Attachments, true)
	if marketing.Default != nil {
		t.Errorf("expected no default target in the second group, got %+v", marketing.Default)
	}

	admin := cfg.Routing[2]
	if len(admin.Rules) != 0 || admin.Default == nil || !slices.Equal(admin.Default.Channels, []string{"ntfy-internal"}) {
		t.Errorf("unexpected third group: %+v", admin)
	}
}

func TestLoadConfig_SMTPOnly(t *testing.T) {
	clearManagedEnv(t)

	cfg, err := loadConfig(t, smtpOnlyJSON)
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	if cfg.Channels == nil || len(cfg.Channels) != 0 {
		t.Errorf("expected empty non-nil channels map, got %#v", cfg.Channels)
	}
	if len(cfg.Routing) != 0 {
		t.Errorf("expected no routing groups, got %d", len(cfg.Routing))
	}
	if cfg.SMTP.Backup != nil {
		t.Errorf("expected no backup account, got %+v", cfg.SMTP.Backup)
	}
	assertEqual(t, "SiteName", cfg.SiteName, "WordPress Site")
	assertEqual(t, "LogLevel", cfg.LogLevel, "info")
}

func TestLoadConfig_UnusedChannelsAllowed(t *testing.T) {
	clearManagedEnv(t)

	cfg, err := loadConfig(t, `{
  "smtp": {"primary": `+validAccountJSON+`},
  "channels": {"paused-channel": {"type": "telegram", "bot_token": "700000002:FakeBotTokenForTestsOnly0000000002", "chat_id": "1002003004006"}}
}`)
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	if len(cfg.Channels) != 1 || len(cfg.Routing) != 0 {
		t.Errorf("expected one unused channel and no routing, got %d channels and %d groups", len(cfg.Channels), len(cfg.Routing))
	}
}

func TestLoadConfig_FromNameAppliedToBothAccounts(t *testing.T) {
	clearManagedEnv(t)
	t.Setenv("SMTP_FROM_NAME", " Orders Desk ")

	cfg, err := loadConfig(t, `{
  "smtp": {
    "primary": `+validAccountJSON+`,
    "backup": {"host": "backup.example.net", "port": 465, "mail": "noreply@example.net", "password": "backup-secret-2"}
  }
}`)
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	assertEqual(t, "Primary.FromName", cfg.SMTP.Primary.FromName, "Orders Desk")
	if cfg.SMTP.Backup == nil {
		t.Fatal("expected backup SMTP account")
	}
	assertEqual(t, "Backup.FromName", cfg.SMTP.Backup.FromName, "Orders Desk")
}

func TestLoadConfig_EnvOverrides(t *testing.T) {
	clearManagedEnv(t)
	t.Setenv("SITE_NAME", "Shop")
	t.Setenv("NOTIFY_LOG_LEVEL", "DEBUG")
	t.Setenv("NOTIFY_RATE_LIMIT_PER_MINUTE", "30")
	t.Setenv("NOTIFY_BURST", "7")
	t.Setenv("NOTIFY_MAX_ATTACHMENT_SIZE_MB", "0")

	cfg, err := loadConfig(t, smtpOnlyJSON)
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	assertEqual(t, "SiteName", cfg.SiteName, "Shop")
	assertEqual(t, "LogLevel", cfg.LogLevel, "debug")
	assertEqual(t, "RateLimitPerMinute", cfg.RateLimitPerMinute, 30)
	assertEqual(t, "BurstLimit", cfg.BurstLimit, 7)
	assertEqual(t, "MaxAttachmentSizeMB", cfg.MaxAttachmentSizeMB, 0)
}

func TestLoadConfig_SiteNameFallback(t *testing.T) {
	tests := []struct {
		name       string
		siteName   string
		siteUser   string
		serverName string
		want       string
	}{
		{name: "site name wins", siteName: "Primary Name", siteUser: "User Name", serverName: "Server Host", want: "Primary Name"},
		{name: "fallback to site user", siteName: "", siteUser: "Secondary User", serverName: "Server Host", want: "Secondary User"},
		{name: "fallback to server name", siteName: "", siteUser: "", serverName: "Tertiary Server", want: "Tertiary Server"},
		{name: "fallback to default", siteName: "", siteUser: "", serverName: "", want: "WordPress Site"},
		{name: "blank site name is skipped", siteName: "\t ", siteUser: "Skipped Fallback", serverName: "", want: "Skipped Fallback"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearManagedEnv(t)
			t.Setenv("SITE_NAME", tt.siteName)
			t.Setenv("SITE_USER", tt.siteUser)
			t.Setenv("SERVER_NAME", tt.serverName)

			cfg, err := loadConfig(t, smtpOnlyJSON)
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			assertEqual(t, "SiteName", cfg.SiteName, tt.want)
		})
	}
}

func TestLoadConfig_AggregatesErrorsInOrder(t *testing.T) {
	clearManagedEnv(t)

	_, err := loadConfig(t, `{
  "smtp": {"primary": {"host": "mail.example.com", "port": 2525, "mail": "noreply@example.com", "password": "primary-secret-1"}},
  "channels": {
    "b-chat": {"bot_token": "700000003:FakeBotTokenForTestsOnly0000000003"},
    "a-chat": {"chat_id": "1002003004007"}
  },
  "routing": [{"emails": ["sales@example.com"]}]
}`)
	want := "/smtp/primary/port: must be 25, 465, or 587\n" +
		"/channels/a-chat/type: missing required member\n" +
		"/channels/b-chat/type: missing required member\n" +
		"/routing/0: must define at least one rule or a default target"
	assertEqual(t, "error", err.Error(), want)
}

func TestLoadConfig_IgnoresLegacyEnv(t *testing.T) {
	clearManagedEnv(t)
	legacy := []struct {
		key   string
		value string
	}{
		{key: "NOTIFY_SMTP_ENABLED", value: "0"},
		{key: "NOTIFY_ADMIN_FILTER_REQUIRED", value: "no"},
		{key: "NOTIFY_CHANNELS", value: "slack"},
		{key: "NOTIFY_ADMIN_EMAILS", value: "legacy@example.com"},
		{key: "NOTIFY_RULE_ALERT_MATCH", value: ".*"},
		{key: "NOTIFY_RULE_ALERT_TARGETS", value: "slack"},
		{key: "NOTIFY_RULE_ALERT_ATTACHMENTS", value: "yes"},
		{key: "NOTIFY_SOCKET_PATH", value: "/tmp/ignored.sock"},
		{key: "MANDATORY_SECRETS_DIR", value: "/tmp/ignored-mandatory"},
		{key: "OPTIONAL_SECRETS_DIR", value: "/tmp/ignored-optional"},
		{key: "NOTIFY_CONFIG_FILE", value: "/tmp/ignored-config"},
	}
	for _, item := range legacy {
		t.Setenv(item.key, item.value)
	}

	cfg, err := loadConfig(t, smtpOnlyJSON)
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	assertEqual(t, "SiteName", cfg.SiteName, "WordPress Site")
	assertEqual(t, "RateLimitPerMinute", cfg.RateLimitPerMinute, 10)
	assertEqual(t, "Channels", len(cfg.Channels), 0)
	assertEqual(t, "Routing", len(cfg.Routing), 0)
}

func TestLoadConfig_ValidationErrorsNeverContainSecrets(t *testing.T) {
	clearManagedEnv(t)

	_, err := loadConfig(t, `{
  "smtp": {
    "primary": {"host": "LEAK_host", "port": 2525, "mail": "LEAK-name <LEAK-mail@example.com>", "password": ""},
    "backup": {"host": "LEAK-backup-host", "port": 1, "mail": "LEAK-backup@example.com", "password": "LEAK-backup-password"}
  },
  "channels": {
    "tg-alerts": {"type": "LEAK-type", "bot_token": "LEAK-bot-token", "chat_id": "LEAK-chat-id"},
    "matrix-ops": {"type": "matrix", "url": "https://LEAK-user:LEAK-password@matrix.example.com", "room_id": "LEAK-room-id", "access_token": ""},
    "ntfy-ops": {"type": "ntfy", "url": "LEAK-url", "topic": "LEAK topic!", "token": "LEAK-token"}
  },
  "routing": [
    {
      "emails": ["LEAK-display <LEAK-first@example.com>", "LEAK-second@example.com", "LEAK-second@example.com"],
      "rules": [{"subject_match": "LEAK-(regex", "channels": ["LEAK-unknown", "tg-alerts", "tg-alerts"]}],
      "default": {"channels": []}
    }
  ]
}`)
	if err == nil {
		t.Fatal("expected validation errors")
	}
	message := err.Error()
	for _, location := range []string{
		"/smtp/primary/host", "/smtp/backup/port", "/channels/tg-alerts/type", "/channels/matrix-ops/url",
		"/channels/ntfy-ops/topic", "/routing/0/emails/2", "/routing/0/rules/0/subject_match",
		"/routing/0/rules/0/channels/2", "/routing/0/default/channels",
	} {
		if !strings.Contains(message, location) {
			t.Errorf("expected an error at %s, got:\n%s", location, message)
		}
	}
	if strings.Contains(message, secretMarker) {
		t.Errorf("validation error leaks a secret value:\n%s", message)
	}
}

func TestConfig_LogValue(t *testing.T) {
	clearManagedEnv(t)

	cfg, err := loadConfig(t, validConfigJSON)
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	rendered := renderLogValue(t, cfg)
	for _, expected := range []string{
		`"site_name":"WordPress Site"`, `"log_level":"info"`, `"smtp_backup_enabled":true`,
		`"channels_count":4`, `"routing_groups_count":3`,
	} {
		if !strings.Contains(rendered, expected) {
			t.Errorf("expected %s in log output, got %s", expected, rendered)
		}
	}
	for _, sensitive := range []string{
		"primary-secret-1", "backup-secret-2", "FakeBotToken", "syt_fake_matrix_token", "tk_fake_orders",
		"noreply@", "sales@", "matrix.example.com", "2001:db8::10", "!marketingRoom",
	} {
		if strings.Contains(rendered, sensitive) {
			t.Errorf("log output discloses %q: %s", sensitive, rendered)
		}
	}

	var nilCfg *Config
	if got := nilCfg.LogValue(); got.Kind() != slog.KindAny || got.Any() != nil {
		t.Errorf("expected empty LogValue for nil Config, got %v", got)
	}
}

func TestLoadConfig_MissingFile(t *testing.T) {
	_, err := LoadConfig(filepath.Join(t.TempDir(), "missing"))
	if err == nil || !strings.HasPrefix(err.Error(), "open configuration file:") {
		t.Fatalf("expected open failure, got %v", err)
	}
}

func TestDefaultConstants(t *testing.T) {
	assertEqual(t, "DefaultConfigPath", DefaultConfigPath, "/run/secrets/notifier_config")
	assertEqual(t, "DefaultSocketPath", DefaultSocketPath, "/var/run/sockets/notify/notify.sock")
	assertEqual(t, "ChannelTypeTelegram", ChannelTypeTelegram, "telegram")
	assertEqual(t, "ChannelTypeMatrix", ChannelTypeMatrix, "matrix")
	assertEqual(t, "ChannelTypeNtfy", ChannelTypeNtfy, "ntfy")
}

func TestParseLogLevel(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want slog.Level
	}{
		{name: "default empty", raw: "", want: slog.LevelInfo},
		{name: "debug lowercase", raw: "debug", want: slog.LevelDebug},
		{name: "debug mixed case with spaces", raw: "  DeBuG ", want: slog.LevelDebug},
		{name: "info uppercase", raw: "INFO", want: slog.LevelInfo},
		{name: "warn mixed case", raw: " WaRn ", want: slog.LevelWarn},
		{name: "warning long form", raw: "warning", want: slog.LevelWarn},
		{name: "error uppercase", raw: "ERROR", want: slog.LevelError},
		{name: "unknown falls back to info", raw: "trace", want: slog.LevelInfo},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertEqual(t, "ParseLogLevel", ParseLogLevel(tt.raw), tt.want)
		})
	}
}
