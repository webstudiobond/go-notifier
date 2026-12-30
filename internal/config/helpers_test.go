package config

import (
	"encoding/json/jsontext"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	validAccountJSON = `{"host":"mail.example.com","port":587,"mail":"noreply@example.com","password":"primary-secret-1"}`

	smtpOnlyJSON = `{"smtp":{"primary":` + validAccountJSON + `}}`

	telegramChannelJSON = `{"type":"telegram","bot_token":"700000001:FakeBotTokenForTestsOnly0000000001","chat_id":"-1002003004005"}`

	validConfigJSON = `{
  "smtp": {
    "primary": {"host": " Mail.Example.COM ", "port": 587, "mail": " noreply@example.com ", "password": " primary-secret-1 "},
    "backup": {"host": "2001:db8::10", "port": 465, "mail": "noreply@example.net", "password": "backup-secret-2"}
  },
  "channels": {
    "tg-sales": {"type": "telegram", "bot_token": "700000001:FakeBotTokenForTestsOnly0000000001", "chat_id": "-1002003004005"},
    "matrix-marketing": {"type": "matrix", "url": "https://matrix.example.com", "room_id": "!marketingRoom:matrix.example.com", "access_token": "syt_fake_matrix_token"},
    "ntfy-orders": {"type": "ntfy", "url": "https://ntfy.example.org/", "topic": "shop-orders", "token": "tk_fake_orders"},
    "ntfy-internal": {"type": "ntfy", "url": "http://ntfy.internal.example:8080", "topic": "internal-alerts", "allow_insecure_http": true}
  },
  "routing": [
    {
      "emails": [" Sales@Example.com ", "ORDERS@example.com"],
      "rules": [
        {"subject_match": "(?i)new order", "channels": ["ntfy-orders", "tg-sales"]},
        {"subject_match": "contact", "channels": ["tg-sales"], "attachments": true}
      ],
      "default": {"channels": ["ntfy-orders"]}
    },
    {
      "emails": ["marketing@example.com"],
      "rules": [{"subject_match": "(?i)lead|campaign", "channels": ["matrix-marketing"], "attachments": true}]
    },
    {
      "emails": ["admin@example.com"],
      "default": {"channels": ["ntfy-internal"]}
    }
  ]
}`

	secretMarker = "LEAK-"
)

type jsonMember struct {
	name     string
	value    string
	required bool
	nullable bool
}

var invalidEmails = []struct {
	name  string
	email string
}{
	{name: "display name", email: "Name <sales@example.com>"},
	{name: "angle brackets", email: "<sales@example.com>"},
	{name: "without at sign", email: "sales.example.com"},
	{name: "two at signs", email: "a@example.com@example.net"},
	{name: "unquoted space", email: "a b@example.com"},
	{name: "embedded newline", email: "sales\n@example.com"},
	{name: "embedded carriage return", email: "sales\r@example.com"},
	{name: "empty address", email: ""},
	{name: "local part too long", email: strings.Repeat("a", maxLocalPartLength+1) + "@example.com"},
	{name: "address too long", email: strings.Repeat("a", maxEmailLength) + "@example.com"},
}

var channelTypes = []string{ChannelTypeTelegram, ChannelTypeMatrix, ChannelTypeNtfy}

var channelMembers = map[string][]jsonMember{
	ChannelTypeTelegram: {
		{name: "bot_token", value: `"700000001:FakeBotTokenForTestsOnly0000000001"`, required: true},
		{name: "chat_id", value: `"-1002003004005"`, required: true},
	},
	ChannelTypeMatrix: {
		{name: "url", value: `"https://alpha.example.com"`, required: true},
		{name: "room_id", value: `"!room:example.com"`, required: true},
		{name: "access_token", value: `"syt_fake_matrix"`, required: true},
		{name: "allow_insecure_http", value: `false`},
	},
	ChannelTypeNtfy: {
		{name: "url", value: `"https://beta.example.org"`, required: true},
		{name: "topic", value: `"alerts"`, required: true},
		{name: "token", value: `"tk_fake_alerts"`},
		{name: "allow_insecure_http", value: `true`},
	},
}

var accountMembers = []jsonMember{
	{name: "host", value: `"mail.example.com"`, required: true},
	{name: "port", value: "587", required: true},
	{name: "mail", value: `"noreply@example.com"`, required: true},
	{name: "password", value: `"fake-phrase"`, required: true},
}

var subjectRuleMembers = []jsonMember{
	{name: "subject_match", value: `"alert"`, required: true},
	{name: "channels", value: `["tg"]`, required: true},
	{name: "attachments", value: `false`},
}

var targetMembers = []jsonMember{
	{name: "channels", value: `["tg"]`, required: true},
	{name: "attachments", value: `true`},
}

var routeGroupMembers = []jsonMember{
	{name: "emails", value: `["a@example.com"]`, required: true},
	{name: "rules", value: "[]"},
	{name: "default", value: jsonObject(targetMembers), nullable: true},
}

func writeConfig(t *testing.T, content string, mode fs.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notifier_config")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write configuration file: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("set configuration file permissions: %v", err)
	}
	return path
}

func loadConfig(t *testing.T, document string) (*Config, error) {
	t.Helper()
	return LoadConfig(writeConfig(t, document, 0o600))
}

func clearManagedEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"SITE_NAME", "SITE_USER", "SERVER_NAME", "SMTP_FROM_NAME",
		"NOTIFY_LOG_LEVEL", "NOTIFY_RATE_LIMIT_PER_MINUTE", "NOTIFY_BURST", "NOTIFY_MAX_ATTACHMENT_SIZE_MB",
	} {
		t.Setenv(key, "")
	}
}

func assertEqual[T comparable](t *testing.T, name string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func accountJSON(host string, port int, mail, auth string) string {
	return `{"host":` + strconv.Quote(host) + `,"port":` + strconv.Itoa(port) +
		`,"mail":` + strconv.Quote(mail) + `,"password":` + strconv.Quote(auth) + `}`
}

func smtpDocument(account string) string {
	return `{"smtp":{"primary":` + account + `}}`
}

func channelsDocument(channels string) string {
	return `{"smtp":{"primary":` + validAccountJSON + `},"channels":` + channels + `}`
}

func routingDocument(routing string) string {
	return `{"smtp":{"primary":` + validAccountJSON + `},"routing":` + routing + `}`
}

func routedDocument(routing string) string {
	return `{"smtp":{"primary":` + validAccountJSON + `},"channels":{"tg":` + telegramChannelJSON + `},"routing":` + routing + `}`
}

func groupDocument(group string) string {
	return `{"routing":[` + group + `]}`
}

func ruleDocument(rule string) string {
	return `{"routing":[{"emails":["a@example.com"],"rules":[` + rule + `]}]}`
}

func targetDocument(target string) string {
	return `{"routing":[{"emails":["a@example.com"],"default":` + target + `}]}`
}

func telegramChannel(members string) string {
	return `{"type":"telegram",` + members + `}`
}

func matrixChannel(members string) string {
	return `{"type":"matrix",` + members + `}`
}

func ntfyChannel(members string) string {
	return `{"type":"ntfy",` + members + `}`
}

func channelObject(channelType string, members []jsonMember) string {
	typeMember := jsonMember{name: "type", value: strconv.Quote(channelType), required: true}
	return jsonObject(append([]jsonMember{typeMember}, members...))
}

func jsonObject(members []jsonMember) string {
	parts := make([]string, 0, len(members))
	for _, member := range members {
		parts = append(parts, strconv.Quote(member.name)+":"+member.value)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func withoutMember(members []jsonMember, index int) []jsonMember {
	return slices.Delete(slices.Clone(members), index, index+1)
}

func withNullMember(members []jsonMember, index int) []jsonMember {
	nulled := slices.Clone(members)
	nulled[index].value = "null"
	return nulled
}

func requiredMembers(members []jsonMember) []jsonMember {
	required := make([]jsonMember, 0, len(members))
	for _, member := range members {
		if member.required {
			required = append(required, member)
		}
	}
	return required
}

func memberNames(members []jsonMember) map[string]struct{} {
	names := make(map[string]struct{}, len(members))
	for _, member := range members {
		names[member.name] = struct{}{}
	}
	return names
}

func quoted(value string) string {
	return strconv.Quote(value)
}

func jsonValue(raw string) jsontext.Value {
	return jsontext.Value(raw)
}
