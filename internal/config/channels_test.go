package config

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestBuildChannel_ValidNames(t *testing.T) {
	for _, name := range []string{"a", "0", "tg-sales", "ntfy_orders", "a1-b2_c3"} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadConfig(t, channelsDocument(`{"`+name+`":`+telegramChannelJSON+`}`))
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			assertEqual(t, "Name", cfg.Channels[name].Name, name)
		})
	}
}

func TestBuildChannel_InvalidNamesAreNotEchoed(t *testing.T) {
	for _, name := range []string{"smtp", "SMTP", "Telegram", "-lead", "_lead", "a b", "a/b", "a.b", "a#b", "", "chat:1", "LEAK-BadKey"} {
		t.Run(name, func(t *testing.T) {
			_, err := loadConfig(t, channelsDocument(`{"`+name+`":`+telegramChannelJSON+`}`))
			want := "/channels: invalid channel name"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestBuildChannel_EntryMustBeObject(t *testing.T) {
	for _, entry := range []string{`"text"`, `[]`, `5`} {
		_, err := loadConfig(t, channelsDocument(`{"tg":`+entry+`}`))
		want := "/channels/tg: expected a JSON object"
		if err == nil || err.Error() != want {
			t.Errorf("entry %s: expected %q, got %v", entry, want, err)
		}
	}

	_, err := loadConfig(t, channelsDocument(`{"tg":null}`))
	want := "/channels/tg: null is not allowed"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildChannel_TypeDiscriminator(t *testing.T) {
	tests := []struct {
		name   string
		member string
		want   string
	}{
		{name: "absent type", member: ``, want: "/channels/tg/type: missing required member"},
		{name: "null type", member: `"type":null`, want: "/channels/tg/type: null is not allowed"},
		{name: "numeric type", member: `"type":5`, want: "/channels/tg/type: expected string, got number"},
		{name: "blank type", member: `"type":""`, want: "/channels/tg/type: unsupported channel type"},
		{name: "unknown type", member: `"type":"LEAK-type"`, want: "/channels/tg/type: unsupported channel type"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(t, channelsDocument(`{"tg":{`+tt.member+`}}`))
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}
}

func TestBuildChannel_RequiredMembers(t *testing.T) {
	for _, channelType := range channelTypes {
		members := channelMembers[channelType]
		for index, member := range members {
			if !member.required {
				continue
			}
			t.Run(channelType+" without "+member.name, func(t *testing.T) {
				channel := channelObject(channelType, withoutMember(members, index))
				_, err := loadConfig(t, channelsDocument(`{"tg":`+channel+`}`))
				want := "/channels/tg/" + member.name + ": missing required member"
				if err == nil || err.Error() != want {
					t.Fatalf("expected %q, got %v", want, err)
				}
			})
		}
	}
}

func TestBuildChannel_OptionalMembersMayBeAbsent(t *testing.T) {
	for _, channelType := range channelTypes {
		t.Run(channelType, func(t *testing.T) {
			channel := channelObject(channelType, requiredMembers(channelMembers[channelType]))
			cfg, err := loadConfig(t, channelsDocument(`{"tg":`+channel+`}`))
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			built := cfg.Channels["tg"]
			if built.Matrix.AllowInsecureHTTP || built.Ntfy.AllowInsecureHTTP || built.Ntfy.Token != "" {
				t.Errorf("expected optional members to stay zero, got %+v", built)
			}
		})
	}
}

func TestBuildChannel_NullMembersRejected(t *testing.T) {
	for _, channelType := range channelTypes {
		members := channelMembers[channelType]
		for index, member := range members {
			t.Run(channelType+" null "+member.name, func(t *testing.T) {
				channel := channelObject(channelType, withNullMember(members, index))
				_, err := loadConfig(t, channelsDocument(`{"tg":`+channel+`}`))
				want := "/channels/tg/" + member.name + ": null is not allowed"
				if err == nil || err.Error() != want {
					t.Fatalf("expected %q, got %v", want, err)
				}
			})
		}
	}
}

func TestBuildChannel_ForeignMembersRejected(t *testing.T) {
	for _, channelType := range channelTypes {
		own := memberNames(channelMembers[channelType])
		for _, foreignType := range channelTypes {
			for _, foreign := range channelMembers[foreignType] {
				if _, shared := own[foreign.name]; shared {
					continue
				}
				t.Run(channelType+" rejects "+foreign.name+" of "+foreignType, func(t *testing.T) {
					members := append(slices.Clone(channelMembers[channelType]), foreign)
					channel := channelObject(channelType, members)
					_, err := loadConfig(t, channelsDocument(`{"tg":`+channel+`}`))
					want := "/channels/tg/" + foreign.name + ": object member is not supported for channel type " + strconv.Quote(channelType)
					if err == nil || err.Error() != want {
						t.Fatalf("expected %q, got %v", want, err)
					}
				})
			}
		}
	}
}

func TestBuildTelegram_BotTokens(t *testing.T) {
	for _, token := range []string{"invalidtoken", "12345", ":ABCdef", "123:", "123:ab cd", "abc:def", "123:ABC/def"} {
		t.Run(token, func(t *testing.T) {
			_, err := loadConfig(t, channelsDocument(`{"tg":`+telegramChannel(`"bot_token":`+quoted(token)+`,"chat_id":"1"`)+`}`))
			want := "/channels/tg/bot_token: invalid Telegram bot token"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestBuildTelegram_ChatIDs(t *testing.T) {
	for _, chatID := range []string{"not-a-number", "0", "-0", "+0", "1.5", "12abc", "9223372036854775808"} {
		t.Run(chatID, func(t *testing.T) {
			_, err := loadConfig(t, channelsDocument(`{"tg":`+telegramChannel(`"bot_token":"700000001:FakeBotTokenForTestsOnly0000000001","chat_id":`+quoted(chatID))+`}`))
			want := "/channels/tg/chat_id: must be a non-zero int64 chat ID"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestBuildTelegram_ValidValuesAreNormalized(t *testing.T) {
	cfg, err := loadConfig(t, channelsDocument(`{"tg":`+telegramChannel(`"bot_token":" 700000004:FakeBotTokenForTestsOnly0000000004 ","chat_id":" -1002003004008 "`)+`}`))
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	assertEqual(t, "BotToken", cfg.Channels["tg"].Telegram.BotToken, "700000004:FakeBotTokenForTestsOnly0000000004")
	assertEqual(t, "ChatID", cfg.Channels["tg"].Telegram.ChatID, "-1002003004008")
	assertEqual(t, "Matrix", cfg.Channels["tg"].Matrix, MatrixConfig{})
}

func TestBuildMatrix_URLPolicy(t *testing.T) {
	withUserInfo := (&url.URL{Scheme: "https", User: url.UserPassword("LEAK-user", "LEAK-pass"), Host: "eta.example.com"}).String()
	tests := []struct {
		name          string
		url           string
		want          string
		allowInsecure bool
	}{
		{name: "https without flag", url: "https://alpha.example.com"},
		{name: "https with port", url: "https://lambda.example.org:8448"},
		{name: "http requires flag", url: "http://beta.example.org", want: "plain http requires allow_insecure_http"},
		{name: "http with flag", url: "http://gamma.example.net", allowInsecure: true},
		{name: "https with flag", url: "https://delta.example.com", allowInsecure: true},
		{name: "ipv6 with flag", url: "http://[2001:db8::1]:8008", allowInsecure: true},
		{name: "ftp scheme", url: "ftp://epsilon.example.org", want: "URL scheme must be http or https"},
		{name: "no scheme", url: "zeta.example.net", want: "URL host is missing"},
		{name: "scheme only", url: "https://", want: "URL host is missing"},
		{name: "embedded user info", url: withUserInfo, want: "URL must not embed credentials"},
		{name: "embedded username only", url: "https://LEAK-user@kappa.example.net", want: "URL must not embed credentials"},
		{name: "query", url: "https://theta.example.org/?token=LEAK-query", want: "URL must not contain a query string"},
		{name: "empty trailing query", url: "https://theta.example.org?", want: "URL must not contain a query string"},
		{name: "fragment", url: "https://iota.example.net/#LEAK-fragment", want: "URL must not contain a fragment"},
		{name: "empty trailing fragment", url: "https://iota.example.net#", want: "URL must not contain a fragment"},
		{name: "unparseable", url: "https://mu example.com", want: "invalid URL structure"},
		{name: "underscore host", url: "https://matrix_example.com", want: "invalid character in domain label"},
		{name: "numeric tld", url: "https://kappa.example.123", want: "top-level domain cannot be purely numeric"},
		{name: "empty url", url: "", want: "must not be empty"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			members := `"url":` + quoted(tt.url) + `,"room_id":"!r:example.com","access_token":"t"`
			if tt.allowInsecure {
				members = `"url":` + quoted(tt.url) + `,"allow_insecure_http":true,"room_id":"!r:example.com","access_token":"t"`
			}
			cfg, err := loadConfig(t, channelsDocument(`{"m":`+matrixChannel(members)+`}`))
			if tt.want != "" {
				want := "/channels/m/url: " + tt.want
				if err == nil || err.Error() != want {
					t.Fatalf("expected %q, got %v", want, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			assertEqual(t, "AllowInsecureHTTP", cfg.Channels["m"].Matrix.AllowInsecureHTTP, tt.allowInsecure)
		})
	}
}

func TestBuildChannel_MalformedHeaderObject(t *testing.T) {
	_, err := buildChannel("tg", jsonValue(`{"type":"telegram","type":"matrix"}`))
	want := "/channels/tg/type: duplicate object member name"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildMatrix_RoomIDs(t *testing.T) {
	tests := []struct {
		name   string
		roomID string
		want   string
	}{
		{name: "empty room id", roomID: "", want: "must not be empty"},
		{name: "missing prefix", roomID: "room:example.com", want: "invalid Matrix room ID: expected prefix '!'"},
		{name: "empty body", roomID: "!", want: "invalid Matrix room ID: room identifier cannot be empty"},
		{name: "empty localpart", roomID: "!:example.com", want: "invalid Matrix room ID: identifier contains invalid characters"},
		{name: "invalid characters", roomID: "!ro*om:example.net", want: "invalid Matrix room ID: identifier contains invalid characters"},
		{name: "empty server", roomID: "!room:", want: "invalid Matrix room ID: server name cannot be empty"},
		{name: "invalid server", roomID: "!room:ex@mple.org", want: "invalid Matrix room ID server: invalid character in domain label"},
		{name: "server port out of range", roomID: "!room:example.com:70000", want: "invalid Matrix room ID server: port must be between 1 and 65535"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := matrixChannel(`"url":"https://alpha.example.com","room_id":` + quoted(tt.roomID) + `,"access_token":"t"`)
			_, err := loadConfig(t, channelsDocument(`{"m":`+channel+`}`))
			want := "/channels/m/room_id: " + tt.want
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}

	for _, roomID := range []string{"!room:example.com", "!0xRqYq5IIruJFFcCLhkzepUfk5m2InboNUkXe3ZTqPs", "!room:example.net:8448"} {
		t.Run(roomID, func(t *testing.T) {
			channel := matrixChannel(`"url":"https://alpha.example.com","room_id":` + quoted(roomID) + `,"access_token":"t"`)
			if _, err := loadConfig(t, channelsDocument(`{"m":`+channel+`}`)); err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
		})
	}
}

func TestBuildMatrix_AccessTokenMustNotBeEmpty(t *testing.T) {
	channel := matrixChannel(`"url":"https://alpha.example.com","room_id":"!r:example.com","access_token":"  "`)
	_, err := loadConfig(t, channelsDocument(`{"m":`+channel+`}`))
	want := "/channels/m/access_token: must not be empty"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildNtfy_Topics(t *testing.T) {
	for _, topic := range []string{"invalid topic!", "a.b", "a/b", "a#b", "", "ö"} {
		t.Run(topic, func(t *testing.T) {
			channel := ntfyChannel(`"url":"https://beta.example.org","topic":` + quoted(topic))
			_, err := loadConfig(t, channelsDocument(`{"n":`+channel+`}`))
			want := "/channels/n/topic: invalid ntfy topic"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestBuildNtfy_OptionalMembers(t *testing.T) {
	tests := []struct {
		name    string
		members string
		wantErr string
	}{
		{name: "token and flag", members: `"url":"http://alpha.example.com","topic":"alerts","token":"tk_fake","allow_insecure_http":true`},
		{name: "token must be a string", members: `"url":"https://beta.example.org","topic":"alerts","token":5`, wantErr: "/channels/n/token: expected string, got number"},
		{name: "flag must be boolean", members: `"url":"https://beta.example.org","topic":"alerts","allow_insecure_http":"true"`, wantErr: "/channels/n/allow_insecure_http: expected boolean, got string"},
		{name: "http requires flag", members: `"url":"http://gamma.example.net","topic":"alerts"`, wantErr: "/channels/n/url: plain http requires allow_insecure_http"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadConfig(t, channelsDocument(`{"n":`+ntfyChannel(tt.members)+`}`))
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("expected %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			assertEqual(t, "Token", cfg.Channels["n"].Ntfy.Token, "tk_fake")
			assertEqual(t, "AllowInsecureHTTP", cfg.Channels["n"].Ntfy.AllowInsecureHTTP, true)
		})
	}
}

func TestBuildChannels_AggregatesInNameOrder(t *testing.T) {
	_, err := loadConfig(t, channelsDocument(`{
  "c-chat": {"type": "telegram"},
  "a-chat": {"type": "LEAK-a"},
  "b-chat": {"type": "LEAK-b"}
}`))
	want := "/channels/a-chat/type: unsupported channel type\n" +
		"/channels/b-chat/type: unsupported channel type\n" +
		"/channels/c-chat/bot_token: missing required member"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildChannel_ErrorsNeverContainSecrets(t *testing.T) {
	for _, channels := range []string{
		`{"LEAK-BadKey":` + telegramChannelJSON + `}`,
		`{"tg":"LEAK-entry"}`,
		`{"tg":{"type":"LEAK-type"}}`,
		`{"tg":{"type":"telegram","chat_id":"LEAK-chat","url":"LEAK-url"}}`,
		`{"tg":{"type":"telegram","bot_token":"LEAK-token"}}`,
		`{"tg":` + telegramChannel(`"chat_id":null`) + `}`,
	} {
		_, err := loadConfig(t, channelsDocument(channels))
		if err == nil {
			t.Errorf("channels %s: expected an error", channels)
			continue
		}
		if strings.Contains(err.Error(), secretMarker) {
			t.Errorf("channel error leaks a secret value: %v", err)
		}
	}
}

func TestValidateURL(t *testing.T) {
	tests := []struct {
		name          string
		rawURL        string
		want          bool
		allowInsecure bool
	}{
		{name: "https domain", rawURL: "https://example.com", want: true},
		{name: "https domain with port", rawURL: "https://matrix.example.net:8448", want: true},
		{name: "http ipv4 with port", rawURL: "http://127.0.0.1:8008", allowInsecure: true, want: true},
		{name: "http ipv6 with port", rawURL: "http://[2001:db8::1]:8008", allowInsecure: true, want: true},
		{name: "http single label", rawURL: "http://synapse:8008", allowInsecure: true, want: true},
		{name: "http without permission", rawURL: "http://example.com"},
		{name: "unsupported scheme", rawURL: "ftp://example.org"},
		{name: "invalid structure", rawURL: "://invalid-url"},
		{name: "missing host", rawURL: "http://"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateURL(tt.rawURL, tt.allowInsecure); (err == nil) != tt.want {
				t.Fatalf("validateURL(%q) error = %v, want valid = %v", tt.rawURL, err, tt.want)
			}
		})
	}
}

func TestValidateRoomID(t *testing.T) {
	tests := []struct {
		name   string
		roomID string
		want   bool
	}{
		{name: "classic format", roomID: "!room:example.com", want: true},
		{name: "opaque v12 format", roomID: "!0xRqYq5IIruJFFcCLhkzepUfk5m2InboNUkXe3ZTqPs", want: true},
		{name: "classic with port", roomID: "!room:example.net:8448", want: true},
		{name: "missing prefix", roomID: "room:example.org"},
		{name: "alias form", roomID: "#room:example.com"},
		{name: "empty body", roomID: "!"},
		{name: "empty localpart", roomID: "!:example.com"},
		{name: "empty server", roomID: "!room:"},
		{name: "invalid local characters", roomID: "!ro*om:example.net"},
		{name: "invalid server characters", roomID: "!room:ex@mple.org"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateRoomID(tt.roomID); (err == nil) != tt.want {
				t.Fatalf("validateRoomID(%q) error = %v, want valid = %v", tt.roomID, err, tt.want)
			}
		})
	}
}
