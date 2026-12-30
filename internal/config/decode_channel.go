package config

import (
	"encoding/json/jsontext"
)

type rawTelegram struct {
	BotToken string
	ChatID   string
}

type rawMatrix struct {
	URL               string
	RoomID            string
	AccessToken       string
	AllowInsecureHTTP bool
}

type rawNtfy struct {
	URL               string
	Topic             string
	Token             string
	AllowInsecureHTTP bool
}

type wireChannel struct {
	Type jsontext.Value `json:"type"`
}

type wireTelegram struct {
	wireChannel
	BotToken jsontext.Value `json:"bot_token"`
	ChatID   jsontext.Value `json:"chat_id"`
}

type wireMatrix struct {
	wireChannel
	URL               jsontext.Value `json:"url"`
	RoomID            jsontext.Value `json:"room_id"`
	AccessToken       jsontext.Value `json:"access_token"`
	AllowInsecureHTTP jsontext.Value `json:"allow_insecure_http"`
}

type wireNtfy struct {
	wireChannel
	URL               jsontext.Value `json:"url"`
	Topic             jsontext.Value `json:"topic"`
	Token             jsontext.Value `json:"token"`
	AllowInsecureHTTP jsontext.Value `json:"allow_insecure_http"`
}

func decodeTelegram(value jsontext.Value, path jsontext.Pointer) (rawTelegram, error) {
	wire, err := decodeObject[wireTelegram](value, path)
	if err != nil {
		return rawTelegram{}, err
	}
	telegram := rawTelegram{}
	if telegram.BotToken, err = decodeRequired[string](wire.BotToken, path.AppendToken("bot_token")); err != nil {
		return rawTelegram{}, err
	}
	if telegram.ChatID, err = decodeRequired[string](wire.ChatID, path.AppendToken("chat_id")); err != nil {
		return rawTelegram{}, err
	}
	return telegram, nil
}

func decodeMatrix(value jsontext.Value, path jsontext.Pointer) (rawMatrix, error) {
	wire, err := decodeObject[wireMatrix](value, path)
	if err != nil {
		return rawMatrix{}, err
	}
	matrix := rawMatrix{}
	if matrix.URL, err = decodeRequired[string](wire.URL, path.AppendToken("url")); err != nil {
		return rawMatrix{}, err
	}
	if matrix.RoomID, err = decodeRequired[string](wire.RoomID, path.AppendToken("room_id")); err != nil {
		return rawMatrix{}, err
	}
	if matrix.AccessToken, err = decodeRequired[string](wire.AccessToken, path.AppendToken("access_token")); err != nil {
		return rawMatrix{}, err
	}
	if matrix.AllowInsecureHTTP, err = decodeOptional[bool](wire.AllowInsecureHTTP, path.AppendToken("allow_insecure_http")); err != nil {
		return rawMatrix{}, err
	}
	return matrix, nil
}

func decodeNtfy(value jsontext.Value, path jsontext.Pointer) (rawNtfy, error) {
	wire, err := decodeObject[wireNtfy](value, path)
	if err != nil {
		return rawNtfy{}, err
	}
	ntfy := rawNtfy{}
	if ntfy.URL, err = decodeRequired[string](wire.URL, path.AppendToken("url")); err != nil {
		return rawNtfy{}, err
	}
	if ntfy.Topic, err = decodeRequired[string](wire.Topic, path.AppendToken("topic")); err != nil {
		return rawNtfy{}, err
	}
	if ntfy.Token, err = decodeOptional[string](wire.Token, path.AppendToken("token")); err != nil {
		return rawNtfy{}, err
	}
	if ntfy.AllowInsecureHTTP, err = decodeOptional[bool](wire.AllowInsecureHTTP, path.AppendToken("allow_insecure_http")); err != nil {
		return rawNtfy{}, err
	}
	return ntfy, nil
}
