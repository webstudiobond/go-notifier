package config

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"reflect"
	"strconv"
)

func translateDecodeError(prefix jsontext.Pointer, err error) error {
	if semantic, ok := errors.AsType[*json.SemanticError](err); ok {
		return semanticError(sanitizeErrorPath(joinPointer(prefix, semantic.JSONPointer)), semantic)
	}
	syntactic, _ := errors.AsType[*jsontext.SyntacticError](err)
	if syntactic == nil {
		return errors.New("invalid configuration document")
	}
	return syntacticError(sanitizeErrorPath(joinPointer(prefix, syntactic.JSONPointer)), syntactic)
}

func sanitizeErrorPath(path jsontext.Pointer) jsontext.Pointer {
	index := 0
	for token := range path.Tokens() {
		if index == 0 && token != "channels" {
			return path
		}
		if index == 1 {
			if !isValidChannelName(token) {
				return channelsPath
			}
			return path
		}
		index++
	}
	return path
}

func semanticError(path jsontext.Pointer, semantic *json.SemanticError) error {
	if errors.Is(semantic.Err, json.ErrUnknownName) {
		return unknownMemberAt(path)
	}
	expected, got := jsonTypeName(semantic.GoType), kindName(semantic.JSONKind)
	if expected == got && semantic.JSONKind == jsontext.KindNumber {
		return invalidAt(path, "expected an integer")
	}
	return invalidAt(path, "expected "+expected+", got "+got)
}

func syntacticError(path jsontext.Pointer, syntactic *jsontext.SyntacticError) error {
	if errors.Is(syntactic.Err, jsontext.ErrDuplicateName) {
		return invalidAt(path, "duplicate object member name")
	}
	reason := "invalid JSON syntax"
	if errors.Is(syntactic.Err, io.ErrUnexpectedEOF) {
		reason = "truncated JSON"
	}
	reason += " at byte offset " + strconv.FormatInt(syntactic.ByteOffset, 10)
	if path != "" {
		return invalidAt(path, reason)
	}
	return errors.New(reason)
}

func joinPointer(prefix, suffix jsontext.Pointer) jsontext.Pointer {
	for token := range suffix.Tokens() {
		prefix = prefix.AppendToken(token)
	}
	return prefix
}

func jsonTypeName(t reflect.Type) string {
	if t != nil {
		switch t.Kind() {
		case reflect.Bool:
			return "boolean"
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
			return "number"
		case reflect.String:
			return "string"
		case reflect.Slice, reflect.Array:
			return "array"
		case reflect.Struct, reflect.Map:
			return "object"
		case reflect.Pointer:
			return jsonTypeName(t.Elem())
		}
	}
	return "value"
}

func kindName(kind jsontext.Kind) string {
	switch kind {
	case jsontext.KindNull:
		return "null"
	case jsontext.KindTrue, jsontext.KindFalse:
		return "boolean"
	case jsontext.KindString:
		return "string"
	case jsontext.KindNumber:
		return "number"
	case jsontext.KindBeginObject:
		return "object"
	case jsontext.KindBeginArray:
		return "array"
	default:
		return "value"
	}
}
