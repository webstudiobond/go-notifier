package config

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"reflect"
	"testing"
)

func TestTranslateDecodeError(t *testing.T) {
	prefix := jsontext.Pointer("/pre")
	tests := []struct {
		err  error
		name string
		want string
	}{
		{name: "nested unknown member", err: &json.SemanticError{Err: json.ErrUnknownName, JSONPointer: "/x"}, want: "/pre/x: unknown object member"},
		{name: "nested port type", err: &json.SemanticError{JSONPointer: "/port", JSONKind: jsontext.KindString, GoType: reflect.TypeFor[int]()}, want: "/pre/port: expected number, got string"},
		{name: "nested fractional port", err: &json.SemanticError{JSONPointer: "/port", JSONKind: jsontext.KindNumber, GoType: reflect.TypeFor[int]()}, want: "/pre/port: expected an integer"},
		{name: "nested pointer target", err: &json.SemanticError{JSONPointer: "/a", JSONKind: jsontext.KindNumber, GoType: reflect.TypeFor[*string]()}, want: "/pre/a: expected string, got number"},
		{name: "nested unknown go type", err: &json.SemanticError{JSONPointer: "/a", GoType: nil}, want: "/pre/a: expected value, got value"},
		{name: "nested unsupported go kind", err: &json.SemanticError{JSONPointer: "/a", JSONKind: jsontext.KindString, GoType: reflect.TypeFor[chan int]()}, want: "/pre/a: expected value, got string"},
		{name: "nested duplicate member", err: &jsontext.SyntacticError{Err: jsontext.ErrDuplicateName, JSONPointer: "/a"}, want: "/pre/a: duplicate object member name"},
		{name: "nested truncated", err: &jsontext.SyntacticError{Err: io.ErrUnexpectedEOF, ByteOffset: 5}, want: "/pre: truncated JSON at byte offset 5"},
		{name: "nested syntax", err: &jsontext.SyntacticError{Err: errors.New("x"), ByteOffset: 7}, want: "/pre: invalid JSON syntax at byte offset 7"},
		{name: "unknown error type", err: errors.New("y"), want: "invalid configuration document"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertEqual(t, "translateDecodeError", translateDecodeError(prefix, tt.err).Error(), tt.want)
		})
	}
}

func TestTranslateDecodeError_AtDocumentRoot(t *testing.T) {
	tests := []struct {
		err  error
		name string
		want string
	}{
		{name: "root unknown member", err: &json.SemanticError{Err: json.ErrUnknownName, JSONPointer: "/x"}, want: "/x: unknown object member"},
		{name: "root truncated", err: &jsontext.SyntacticError{Err: io.ErrUnexpectedEOF, ByteOffset: 5}, want: "truncated JSON at byte offset 5"},
		{name: "root syntax", err: &jsontext.SyntacticError{Err: errors.New("x"), ByteOffset: 7}, want: "invalid JSON syntax at byte offset 7"},
		{name: "unknown error", err: errors.New("y"), want: "invalid configuration document"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertEqual(t, "translateDecodeError", translateDecodeError(documentRoot, tt.err).Error(), tt.want)
		})
	}
}

func TestKindName(t *testing.T) {
	assertEqual(t, "null", kindName(jsontext.KindNull), "null")
	assertEqual(t, "true", kindName(jsontext.KindTrue), "boolean")
	assertEqual(t, "false", kindName(jsontext.KindFalse), "boolean")
	assertEqual(t, "string", kindName(jsontext.KindString), "string")
	assertEqual(t, "number", kindName(jsontext.KindNumber), "number")
	assertEqual(t, "object", kindName(jsontext.KindBeginObject), "object")
	assertEqual(t, "array", kindName(jsontext.KindBeginArray), "array")
	assertEqual(t, "invalid", kindName(jsontext.KindInvalid), "value")
}

func TestJSONTypeName(t *testing.T) {
	assertEqual(t, "bool", jsonTypeName(reflect.TypeFor[bool]()), "boolean")
	assertEqual(t, "int64", jsonTypeName(reflect.TypeFor[int64]()), "number")
	assertEqual(t, "byte slice", jsonTypeName(reflect.TypeFor[[]byte]()), "array")
	assertEqual(t, "string", jsonTypeName(reflect.TypeFor[string]()), "string")
	assertEqual(t, "struct", jsonTypeName(reflect.TypeFor[rawAccount]()), "object")
	assertEqual(t, "map", jsonTypeName(reflect.TypeFor[map[string]jsontext.Value]()), "object")
	assertEqual(t, "nil", jsonTypeName(nil), "value")
}

func TestJoinPointer(t *testing.T) {
	tests := []struct {
		name   string
		prefix jsontext.Pointer
		suffix jsontext.Pointer
		want   jsontext.Pointer
	}{
		{name: "empty suffix", prefix: "/a", suffix: "", want: "/a"},
		{name: "empty prefix", prefix: "", suffix: "/b/c", want: "/b/c"},
		{name: "both", prefix: "/a", suffix: "/d/e", want: "/a/d/e"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertEqual(t, "joinPointer", joinPointer(tt.prefix, tt.suffix), tt.want)
		})
	}
}
