// Package config loads the secret JSON configuration and the operational environment settings.
package config

import (
	"errors"
	"log/slog"
)

const (
	// DefaultConfigPath is the hardcoded location of the secret JSON configuration file.
	DefaultConfigPath = "/run/secrets/notifier_config"
	// DefaultSocketPath is the hardcoded location of the Unix domain socket used by the daemon API.
	DefaultSocketPath = "/var/run/sockets/notify/notify.sock"

	// ChannelTypeTelegram identifies a Telegram Bot API channel.
	ChannelTypeTelegram = "telegram"
	// ChannelTypeMatrix identifies a Matrix homeserver channel.
	ChannelTypeMatrix = "matrix"
	// ChannelTypeNtfy identifies an ntfy channel.
	ChannelTypeNtfy = "ntfy"
)

// Config is the validated runtime configuration merged from the secret file and the environment.
type Config struct {
	SiteName            string
	LogLevel            string
	SMTP                SMTPConfig
	Channels            map[string]ChannelConfig
	Routing             []RouteGroup
	MaxAttachmentSizeMB int
	RateLimitPerMinute  int
	BurstLimit          int
}

// LoadConfig reads and validates the secret JSON configuration file and applies operational environment settings.
func LoadConfig(configPath string) (*Config, error) {
	data, err := readConfigFile(configPath)
	if err != nil {
		return nil, err
	}
	raw, err := decodeConfig(data)
	if err != nil {
		return nil, err
	}
	return buildConfig(raw, loadEnvSettings())
}

func buildConfig(raw *rawConfig, env envSettings) (*Config, error) {
	smtpCfg, smtpErr := buildSMTP(raw.SMTP, env.SMTPFromName)
	channels, channelsErr := buildChannels(raw.Channels)
	routing, routingErr := buildRouting(raw.Routing, raw.Channels)
	if err := errors.Join(smtpErr, channelsErr, routingErr); err != nil {
		return nil, err
	}
	return &Config{
		SiteName:            env.SiteName,
		LogLevel:            env.LogLevel,
		SMTP:                smtpCfg,
		Channels:            channels,
		Routing:             routing,
		MaxAttachmentSizeMB: env.MaxAttachmentSizeMB,
		RateLimitPerMinute:  env.RateLimitPerMinute,
		BurstLimit:          env.BurstLimit,
	}, nil
}

// LogValue exposes only non-secret metadata so that logging a Config never discloses secrets.
func (c *Config) LogValue() slog.Value {
	if c == nil {
		return slog.Value{}
	}
	return slog.GroupValue(
		slog.String("site_name", c.SiteName),
		slog.String("log_level", c.LogLevel),
		slog.Bool("smtp_backup_enabled", c.SMTP.Backup != nil),
		slog.Int("channels_count", len(c.Channels)),
		slog.Int("routing_groups_count", len(c.Routing)),
	)
}

// ParseLogLevel translates a configured log level name into its slog.Level equivalent.
func ParseLogLevel(raw string) slog.Level {
	_, level := normalizeLogLevel(raw)
	return level
}
