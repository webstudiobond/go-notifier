package config

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// TelegramConfig holds the Bot API credentials of a Telegram channel.
type TelegramConfig struct {
	BotToken string
	ChatID   string
}

// MatrixConfig holds the homeserver endpoint and credentials of a Matrix channel.
type MatrixConfig struct {
	URL               string
	RoomID            string
	AccessToken       string
	AllowInsecureHTTP bool
}

// NtfyConfig holds the server endpoint and credentials of an ntfy channel.
type NtfyConfig struct {
	URL               string
	Topic             string
	Token             string
	AllowInsecureHTTP bool
}

// ChannelConfig describes one named messenger channel; only the section matching Type is populated.
type ChannelConfig struct {
	Name     string
	Type     string
	Telegram TelegramConfig
	Matrix   MatrixConfig
	Ntfy     NtfyConfig
}

const (
	channelNamePattern       = `^[a-z0-9][a-z0-9_-]*$`
	telegramBotFormatPattern = `^\d+:[A-Za-z0-9_-]+$`
	ntfyTopicPattern         = `^[A-Za-z0-9_-]+$`
)

var (
	channelNameRegexp       = regexp.MustCompile(channelNamePattern)
	telegramBotFormatRegexp = regexp.MustCompile(telegramBotFormatPattern)
	ntfyTopicRegexp         = regexp.MustCompile(ntfyTopicPattern)
)

func isValidChannelName(name string) bool {
	return name != "smtp" && channelNameRegexp.MatchString(name)
}

func buildChannels(raw map[string]jsontext.Value) (map[string]ChannelConfig, error) {
	channels := make(map[string]ChannelConfig, len(raw))
	errs := make([]error, 0, len(raw))
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		channel, err := buildChannel(name, raw[name])
		if err != nil {
			errs = append(errs, err)
			continue
		}
		channels[name] = channel
	}
	return channels, errors.Join(errs...)
}

func buildChannel(name string, raw jsontext.Value) (ChannelConfig, error) {
	path := channelsPath.AppendToken(name)
	if !isValidChannelName(name) {
		return ChannelConfig{}, invalidAt(channelsPath, "invalid channel name")
	}
	if err := checkObjectKind(raw, path); err != nil {
		return ChannelConfig{}, err
	}
	var header wireChannel
	if err := json.Unmarshal(raw, &header); err != nil {
		return ChannelConfig{}, translateDecodeError(path, err)
	}
	channelType, typeErr := decodeRequired[string](header.Type, path.AppendToken("type"))
	if typeErr != nil {
		return ChannelConfig{}, typeErr
	}
	channel := ChannelConfig{Name: name, Type: channelType}
	switch channelType {
	case ChannelTypeTelegram:
		decoded, decodeErr := decodeTelegram(raw, path)
		if decodeErr != nil {
			return ChannelConfig{}, channelDecodeError(decodeErr, channelType)
		}
		channel.Telegram = TelegramConfig{
			BotToken: strings.TrimSpace(decoded.BotToken),
			ChatID:   strings.TrimSpace(decoded.ChatID),
		}
		return channel, validateTelegram(path, channel.Telegram)
	case ChannelTypeMatrix:
		decoded, decodeErr := decodeMatrix(raw, path)
		if decodeErr != nil {
			return ChannelConfig{}, channelDecodeError(decodeErr, channelType)
		}
		channel.Matrix = MatrixConfig{
			URL:               strings.TrimSpace(decoded.URL),
			RoomID:            strings.TrimSpace(decoded.RoomID),
			AccessToken:       strings.TrimSpace(decoded.AccessToken),
			AllowInsecureHTTP: decoded.AllowInsecureHTTP,
		}
		return channel, validateMatrix(path, channel.Matrix)
	case ChannelTypeNtfy:
		decoded, decodeErr := decodeNtfy(raw, path)
		if decodeErr != nil {
			return ChannelConfig{}, channelDecodeError(decodeErr, channelType)
		}
		channel.Ntfy = NtfyConfig{
			URL:               strings.TrimSpace(decoded.URL),
			Topic:             strings.TrimSpace(decoded.Topic),
			Token:             strings.TrimSpace(decoded.Token),
			AllowInsecureHTTP: decoded.AllowInsecureHTTP,
		}
		return channel, validateNtfy(path, channel.Ntfy)
	default:
		return ChannelConfig{}, invalidAt(path.AppendToken("type"), "unsupported channel type")
	}
}

func channelDecodeError(err error, channelType string) error {
	unknown, ok := errors.AsType[*unknownMemberError](err)
	if !ok {
		return err
	}
	return invalidAt(unknown.path, "object member is not supported for channel type "+strconv.Quote(channelType))
}

func validateTelegram(path jsontext.Pointer, telegram TelegramConfig) error {
	errs := make([]error, 0, 2)
	if !telegramBotFormatRegexp.MatchString(telegram.BotToken) {
		errs = append(errs, invalidAt(path.AppendToken("bot_token"), "invalid Telegram bot token"))
	}
	chatID, parseErr := strconv.ParseInt(telegram.ChatID, 10, 64)
	if parseErr != nil || chatID == 0 {
		errs = append(errs, invalidAt(path.AppendToken("chat_id"), "must be a non-zero int64 chat ID"))
	}
	return errors.Join(errs...)
}

func validateMatrix(path jsontext.Pointer, matrix MatrixConfig) error {
	errs := make([]error, 0, 3)
	errs = append(errs, validateURLMember(matrix.URL, matrix.AllowInsecureHTTP, path.AppendToken("url"))...)
	if matrix.RoomID == "" {
		errs = append(errs, invalidAt(path.AppendToken("room_id"), "must not be empty"))
	} else if err := validateRoomID(matrix.RoomID); err != nil {
		errs = append(errs, invalidAt(path.AppendToken("room_id"), err.Error()))
	}
	if matrix.AccessToken == "" {
		errs = append(errs, invalidAt(path.AppendToken("access_token"), "must not be empty"))
	}
	return errors.Join(errs...)
}

func validateNtfy(path jsontext.Pointer, ntfy NtfyConfig) error {
	errs := make([]error, 0, 2)
	errs = append(errs, validateURLMember(ntfy.URL, ntfy.AllowInsecureHTTP, path.AppendToken("url"))...)
	if !ntfyTopicRegexp.MatchString(ntfy.Topic) {
		errs = append(errs, invalidAt(path.AppendToken("topic"), "invalid ntfy topic"))
	}
	return errors.Join(errs...)
}

func validateURLMember(rawURL string, allowInsecure bool, path jsontext.Pointer) []error {
	if rawURL == "" {
		return []error{invalidAt(path, "must not be empty")}
	}
	if err := validateURL(rawURL, allowInsecure); err != nil {
		return []error{invalidAt(path, err.Error())}
	}
	return nil
}

func isValidRoomLocalpart(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '=' || c == '/' || c == '+' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validateRoomID(roomID string) error {
	if !strings.HasPrefix(roomID, "!") {
		return errors.New("invalid Matrix room ID: expected prefix '!'")
	}
	body := roomID[1:]
	if body == "" {
		return errors.New("invalid Matrix room ID: room identifier cannot be empty")
	}
	parts := strings.SplitN(body, ":", 2)
	if parts[0] == "" || !isValidRoomLocalpart(parts[0]) {
		return errors.New("invalid Matrix room ID: identifier contains invalid characters")
	}
	if len(parts) == 2 {
		if parts[1] == "" {
			return errors.New("invalid Matrix room ID: server name cannot be empty")
		}
		if err := validateServerName(parts[1]); err != nil {
			return fmt.Errorf("invalid Matrix room ID server: %w", err)
		}
	}
	return nil
}

func validateURL(rawURL string, allowInsecure bool) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("invalid URL structure")
	}
	if !parsed.IsAbs() || parsed.Host == "" {
		return errors.New("URL host is missing")
	}
	switch {
	case parsed.Scheme == "https":
	case parsed.Scheme == "http" && allowInsecure:
	case parsed.Scheme == "http":
		return errors.New("plain http requires allow_insecure_http")
	default:
		return errors.New("URL scheme must be http or https")
	}
	switch {
	case parsed.User != nil:
		return errors.New("URL must not embed credentials")
	case parsed.RawQuery != "" || parsed.ForceQuery:
		return errors.New("URL must not contain a query string")
	case parsed.Fragment != "" || strings.Contains(rawURL, "#"):
		return errors.New("URL must not contain a fragment")
	}
	return validateServerName(parsed.Host)
}
