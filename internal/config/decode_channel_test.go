package config

import (
	"encoding/json/jsontext"
	"errors"
	"testing"
)

func TestDecodeTelegram(t *testing.T) {
	path := jsontext.Pointer("/channels/tg")

	telegram, err := decodeTelegram(jsonValue(`{"type":"telegram","bot_token":"700000002:FakeBotTokenForTestsOnly0000000002","chat_id":"-1002003004006"}`), path)
	if err != nil {
		t.Fatalf("decodeTelegram unexpected error: %v", err)
	}
	assertEqual(t, "BotToken", telegram.BotToken, "700000002:FakeBotTokenForTestsOnly0000000002")
	assertEqual(t, "ChatID", telegram.ChatID, "-1002003004006")

	tests := []struct {
		name  string
		want  string
		value jsontext.Value
	}{
		{name: "array entry", value: jsonValue(`[]`), want: "/channels/tg: expected a JSON object"},
		{name: "without bot token", value: jsonValue(`{"type":"telegram","chat_id":"1"}`), want: "/channels/tg/bot_token: missing required member"},
		{name: "null chat id", value: jsonValue(`{"type":"telegram","bot_token":"b","chat_id":null}`), want: "/channels/tg/chat_id: null is not allowed"},
		{name: "numeric chat id", value: jsonValue(`{"type":"telegram","bot_token":"b","chat_id":1}`), want: "/channels/tg/chat_id: expected string, got number"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err = decodeTelegram(tt.value, path)
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}

	_, err = decodeTelegram(jsonValue(`{"type":"telegram","bot_token":"b","chat_id":"1","url":"x"}`), path)
	unknown, ok := errors.AsType[*unknownMemberError](err)
	if !ok || unknown.path != jsontext.Pointer("/channels/tg/url") {
		t.Fatalf("expected the unknown member error at /channels/tg/url, got %v", err)
	}
}

func TestDecodeMatrix(t *testing.T) {
	path := jsontext.Pointer("/channels/matrix-alerts")

	matrix, err := decodeMatrix(jsonValue(`{"type":"matrix","url":"https://alpha.example.com","room_id":"!r:example.com","access_token":"fake","allow_insecure_http":true}`), path)
	if err != nil {
		t.Fatalf("decodeMatrix unexpected error: %v", err)
	}
	assertEqual(t, "URL", matrix.URL, "https://alpha.example.com")
	assertEqual(t, "RoomID", matrix.RoomID, "!r:example.com")
	assertEqual(t, "AccessToken", matrix.AccessToken, "fake")
	assertEqual(t, "AllowInsecureHTTP", matrix.AllowInsecureHTTP, true)

	minimal, err := decodeMatrix(jsonValue(`{"type":"matrix","url":"https://alpha.example.com","room_id":"!r:example.com","access_token":"fake"}`), path)
	if err != nil {
		t.Fatalf("decodeMatrix unexpected error without optional members: %v", err)
	}
	assertEqual(t, "AllowInsecureHTTP", minimal.AllowInsecureHTTP, false)

	tests := []struct {
		name  string
		want  string
		value jsontext.Value
	}{
		{name: "string entry", value: jsonValue(`"text"`), want: "/channels/matrix-alerts: expected a JSON object"},
		{name: "without url", value: jsonValue(`{"type":"matrix","room_id":"!r:example.com","access_token":"fake"}`), want: "/channels/matrix-alerts/url: missing required member"},
		{name: "without room id", value: jsonValue(`{"type":"matrix","url":"https://alpha.example.com","access_token":"fake"}`), want: "/channels/matrix-alerts/room_id: missing required member"},
		{name: "without access token", value: jsonValue(`{"type":"matrix","url":"https://alpha.example.com","room_id":"!r:example.com"}`), want: "/channels/matrix-alerts/access_token: missing required member"},
		{name: "null insecure flag", value: jsonValue(`{"type":"matrix","url":"https://alpha.example.com","room_id":"!r:example.com","access_token":"fake","allow_insecure_http":null}`), want: "/channels/matrix-alerts/allow_insecure_http: null is not allowed"},
		{name: "string insecure flag", value: jsonValue(`{"type":"matrix","url":"https://alpha.example.com","room_id":"!r:example.com","access_token":"fake","allow_insecure_http":"true"}`), want: "/channels/matrix-alerts/allow_insecure_http: expected boolean, got string"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err = decodeMatrix(tt.value, path)
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}

	_, err = decodeMatrix(jsonValue(`{"type":"matrix","url":"https://alpha.example.com","room_id":"!r:example.com","access_token":"fake","topic":"alerts"}`), path)
	unknown, ok := errors.AsType[*unknownMemberError](err)
	if !ok || unknown.path != jsontext.Pointer("/channels/matrix-alerts/topic") {
		t.Fatalf("expected the unknown member error at /channels/matrix-alerts/topic, got %v", err)
	}
}

func TestDecodeNtfy(t *testing.T) {
	path := jsontext.Pointer("/channels/ntfy-orders")

	ntfy, err := decodeNtfy(jsonValue(`{"type":"ntfy","url":"https://beta.example.org","topic":"alerts","token":"fake","allow_insecure_http":true}`), path)
	if err != nil {
		t.Fatalf("decodeNtfy unexpected error: %v", err)
	}
	assertEqual(t, "URL", ntfy.URL, "https://beta.example.org")
	assertEqual(t, "Topic", ntfy.Topic, "alerts")
	assertEqual(t, "Token", ntfy.Token, "fake")
	assertEqual(t, "AllowInsecureHTTP", ntfy.AllowInsecureHTTP, true)

	minimal, err := decodeNtfy(jsonValue(`{"type":"ntfy","url":"https://beta.example.org","topic":"alerts"}`), path)
	if err != nil {
		t.Fatalf("decodeNtfy unexpected error without optional members: %v", err)
	}
	assertEqual(t, "Token", minimal.Token, "")
	assertEqual(t, "AllowInsecureHTTP", minimal.AllowInsecureHTTP, false)

	tests := []struct {
		name  string
		want  string
		value jsontext.Value
	}{
		{name: "null entry", value: jsonValue(`null`), want: "/channels/ntfy-orders: null is not allowed"},
		{name: "without server url", value: jsonValue(`{"type":"ntfy","topic":"alerts"}`), want: "/channels/ntfy-orders/url: missing required member"},
		{name: "without topic", value: jsonValue(`{"type":"ntfy","url":"https://beta.example.org"}`), want: "/channels/ntfy-orders/topic: missing required member"},
		{name: "null token", value: jsonValue(`{"type":"ntfy","url":"https://beta.example.org","topic":"alerts","token":null}`), want: "/channels/ntfy-orders/token: null is not allowed"},
		{name: "numeric token", value: jsonValue(`{"type":"ntfy","url":"https://beta.example.org","topic":"alerts","token":5}`), want: "/channels/ntfy-orders/token: expected string, got number"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err = decodeNtfy(tt.value, path)
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}

	_, err = decodeNtfy(jsonValue(`{"type":"ntfy","url":"https://beta.example.org","topic":"alerts","room_id":"!r:example.com"}`), path)
	unknown, ok := errors.AsType[*unknownMemberError](err)
	if !ok || unknown.path != jsontext.Pointer("/channels/ntfy-orders/room_id") {
		t.Fatalf("expected the unknown member error at /channels/ntfy-orders/room_id, got %v", err)
	}
}
