package config

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
)

const (
	defaultSiteName           = "WordPress Site"
	defaultRateLimitPerMinute = 10
	defaultBurstLimit         = 5
	defaultMaxAttachmentMB    = 10
)

type envSettings struct {
	SiteName            string
	SMTPFromName        string
	LogLevel            string
	MaxAttachmentSizeMB int
	RateLimitPerMinute  int
	BurstLimit          int
}

func loadEnvSettings() envSettings {
	logLevelName, _ := normalizeLogLevel(os.Getenv("NOTIFY_LOG_LEVEL"))

	return envSettings{
		SiteName:            resolveSiteName(),
		SMTPFromName:        strings.TrimSpace(os.Getenv("SMTP_FROM_NAME")),
		LogLevel:            logLevelName,
		MaxAttachmentSizeMB: parsePositiveInt(os.Getenv("NOTIFY_MAX_ATTACHMENT_SIZE_MB"), defaultMaxAttachmentMB),
		RateLimitPerMinute:  parsePositiveInt(os.Getenv("NOTIFY_RATE_LIMIT_PER_MINUTE"), defaultRateLimitPerMinute),
		BurstLimit:          parsePositiveInt(os.Getenv("NOTIFY_BURST"), defaultBurstLimit),
	}
}

func resolveSiteName() string {
	for _, key := range []string{"SITE_NAME", "SITE_USER", "SERVER_NAME"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return defaultSiteName
}

func parsePositiveInt(raw string, fallback int) int {
	parsed, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || parsed < 0 {
		return fallback
	}
	return parsed
}

func normalizeLogLevel(raw string) (string, slog.Level) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return "debug", slog.LevelDebug
	case "warn", "warning":
		return "warn", slog.LevelWarn
	case "error":
		return "error", slog.LevelError
	default:
		return "info", slog.LevelInfo
	}
}
