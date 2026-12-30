package config

import (
	"log/slog"
	"testing"
)

func TestResolveSiteName(t *testing.T) {
	tests := []struct {
		name       string
		siteName   string
		siteUser   string
		serverName string
		want       string
	}{
		{name: "site name wins", siteName: "Alpha Site", siteUser: "Beta User", serverName: "gamma.example", want: "Alpha Site"},
		{name: "fallback to site user", siteName: "", siteUser: "Delta User", serverName: "epsilon.example", want: "Delta User"},
		{name: "fallback to server name", siteName: "", siteUser: "", serverName: "zeta.example", want: "zeta.example"},
		{name: "fallback to default", siteName: "", siteUser: "", serverName: "", want: "WordPress Site"},
		{name: "surrounding spaces are trimmed", siteName: "  Eta Site  ", siteUser: "", serverName: "", want: "Eta Site"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SITE_NAME", tt.siteName)
			t.Setenv("SITE_USER", tt.siteUser)
			t.Setenv("SERVER_NAME", tt.serverName)

			assertEqual(t, "resolveSiteName", resolveSiteName(), tt.want)
		})
	}
}

func TestParsePositiveInt(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		fallback int
		want     int
	}{
		{name: "empty input", raw: "", fallback: 10, want: 10},
		{name: "negative input", raw: "-5", fallback: 10, want: 10},
		{name: "non numeric", raw: "many", fallback: 15, want: 15},
		{name: "positive", raw: "42", fallback: 10, want: 42},
		{name: "zero is kept", raw: "0", fallback: 10, want: 0},
		{name: "surrounding spaces are trimmed", raw: "  7 ", fallback: 10, want: 7},
		{name: "explicit plus sign", raw: "+3", fallback: 10, want: 3},
		{name: "overflow falls back", raw: "18446744073709551616", fallback: 10, want: 10},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertEqual(t, "parsePositiveInt", parsePositiveInt(tt.raw, tt.fallback), tt.want)
		})
	}
}

func TestNormalizeLogLevel(t *testing.T) {
	tests := []struct {
		raw      string
		wantName string
		wantLvl  slog.Level
	}{
		{raw: "", wantName: "info", wantLvl: slog.LevelInfo},
		{raw: " DEBUG ", wantName: "debug", wantLvl: slog.LevelDebug},
		{raw: "WARN", wantName: "warn", wantLvl: slog.LevelWarn},
		{raw: "warning", wantName: "warn", wantLvl: slog.LevelWarn},
		{raw: "ERROR", wantName: "error", wantLvl: slog.LevelError},
		{raw: "fatal", wantName: "info", wantLvl: slog.LevelInfo},
	}

	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			name, lvl := normalizeLogLevel(tt.raw)
			assertEqual(t, "name", name, tt.wantName)
			assertEqual(t, "level", lvl, tt.wantLvl)
		})
	}
}

func TestLoadEnvSettings(t *testing.T) {
	clearManagedEnv(t)
	t.Setenv("SITE_USER", "theta")
	t.Setenv("SMTP_FROM_NAME", "  Iota Desk  ")
	t.Setenv("NOTIFY_LOG_LEVEL", "warn")
	t.Setenv("NOTIFY_RATE_LIMIT_PER_MINUTE", "45")
	t.Setenv("NOTIFY_BURST", "9")
	t.Setenv("NOTIFY_MAX_ATTACHMENT_SIZE_MB", "0")

	env := loadEnvSettings()
	assertEqual(t, "SiteName", env.SiteName, "theta")
	assertEqual(t, "SMTPFromName", env.SMTPFromName, "Iota Desk")
	assertEqual(t, "LogLevel", env.LogLevel, "warn")
	assertEqual(t, "RateLimitPerMinute", env.RateLimitPerMinute, 45)
	assertEqual(t, "BurstLimit", env.BurstLimit, 9)
	assertEqual(t, "MaxAttachmentSizeMB", env.MaxAttachmentSizeMB, 0)
}

func TestLoadEnvSettings_Defaults(t *testing.T) {
	clearManagedEnv(t)

	env := loadEnvSettings()
	assertEqual(t, "SiteName", env.SiteName, "WordPress Site")
	assertEqual(t, "SMTPFromName", env.SMTPFromName, "")
	assertEqual(t, "LogLevel", env.LogLevel, "info")
	assertEqual(t, "RateLimitPerMinute", env.RateLimitPerMinute, 10)
	assertEqual(t, "BurstLimit", env.BurstLimit, 5)
	assertEqual(t, "MaxAttachmentSizeMB", env.MaxAttachmentSizeMB, 10)
}
