package config

import (
	"encoding/json/jsontext"
	"testing"
)

func decodeRawString(value jsontext.Value, _ jsontext.Pointer) (string, error) {
	return string(value), nil
}

func decodeObjectError[T any](value jsontext.Value, path jsontext.Pointer) error {
	_, err := decodeObject[T](value, path)
	return err
}

func decodeRequiredError[T any](value jsontext.Value, path jsontext.Pointer) error {
	_, err := decodeRequired[T](value, path)
	return err
}

func decodeOptionalError[T any](value jsontext.Value, path jsontext.Pointer) error {
	_, err := decodeOptional[T](value, path)
	return err
}

func decodeListError[T any](value jsontext.Value, path jsontext.Pointer) error {
	_, err := decodeList[T](value, path, decodeRequired[T])
	return err
}

var valueDecoders = []struct {
	decode        func(jsontext.Value, jsontext.Pointer) error
	name          string
	expectsObject bool
	requiresValue bool
	optional      bool
}{
	{decode: checkObjectKind, name: "kind check", expectsObject: true},
	{decode: decodeObjectError[wireAccount], name: "object", expectsObject: true},
	{decode: decodeRequiredError[string], name: "required member", requiresValue: true},
	{decode: decodeOptionalError[bool], name: "optional member", optional: true},
	{decode: decodeListError[string], name: "list", requiresValue: true},
}

var nonObjectValues = []struct {
	name  string
	value jsontext.Value
}{
	{name: "array", value: jsonValue(`[]`)},
	{name: "string", value: jsonValue(`"s"`)},
	{name: "number", value: jsonValue(`1`)},
	{name: "boolean", value: jsonValue(`false`)},
}

func TestIsAbsent(t *testing.T) {
	for _, value := range []jsontext.Value{nil, jsonValue("")} {
		if !isAbsent(value) {
			t.Errorf("expected %q to be absent", value)
		}
	}
	for _, value := range []jsontext.Value{jsonValue(`null`), jsonValue(`0`), jsonValue(`""`), jsonValue(`[]`)} {
		if isAbsent(value) {
			t.Errorf("expected %q to be present", value)
		}
	}
}

func TestIsAbsentOrNull(t *testing.T) {
	for _, value := range []jsontext.Value{nil, jsonValue(`null`), jsonValue(` null `)} {
		if !isAbsentOrNull(value) {
			t.Errorf("expected %q to be absent or null", value)
		}
	}
	for _, value := range []jsontext.Value{jsonValue(`{}`), jsonValue(`[]`), jsonValue(`0`), jsonValue(`false`)} {
		if isAbsentOrNull(value) {
			t.Errorf("expected %q to be present", value)
		}
	}
}

func TestCheckObjectKind(t *testing.T) {
	path := jsontext.Pointer("/x")

	for _, value := range []jsontext.Value{jsonValue(`{"a":1}`), jsonValue(`{}`)} {
		if err := checkObjectKind(value, path); err != nil {
			t.Errorf("checkObjectKind(%q) unexpected error: %v", value, err)
		}
	}

	if err := checkObjectKind(jsonValue(`null`), path); err == nil || err.Error() != "/x: null is not allowed" {
		t.Errorf("expected the null error, got %v", err)
	}

	for _, tt := range nonObjectValues {
		t.Run(tt.name, func(t *testing.T) {
			err := checkObjectKind(tt.value, path)
			want := "/x: expected a JSON object"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestDecodeObject(t *testing.T) {
	path := jsontext.Pointer("/x")

	object, err := decodeObject[wireAccount](jsonValue(`{"host":"mail.example.com","port":587}`), path)
	if err != nil {
		t.Fatalf("decodeObject unexpected error: %v", err)
	}
	if string(object.Host) != `"mail.example.com"` || string(object.Port) != "587" {
		t.Errorf("unexpected decoded members: %+v", object)
	}

	tests := []struct {
		name  string
		want  string
		value jsontext.Value
	}{
		{name: "unknown member in object", value: jsonValue(`{"tls":true}`), want: "/x/tls: unknown object member"},
		{name: "duplicate member in object", value: jsonValue(`{"host":"mail.example.com","host":"other.example.com"}`), want: "/x/host: duplicate object member name"},
		{name: "invalid syntax in object", value: jsonValue(`{"host":}`), want: "/x/host: invalid JSON syntax at byte offset 8"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err = decodeObjectError[wireAccount](tt.value, path)
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}
}

func TestDecodeRequired(t *testing.T) {
	path := jsontext.Pointer("/x")

	got, err := decodeRequired[string](jsonValue(`"587"`), path)
	if err != nil {
		t.Fatalf("decodeRequired unexpected error: %v", err)
	}
	assertEqual(t, "value", got, "587")

	err = decodeRequiredError[string](jsonValue(`5`), path)
	want := "/x: expected string, got number"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestDecodeOptional(t *testing.T) {
	path := jsontext.Pointer("/x")

	got, err := decodeOptional[bool](nil, path)
	if err != nil {
		t.Fatalf("decodeOptional unexpected error for an absent member: %v", err)
	}
	assertEqual(t, "absent value", got, false)

	got, err = decodeOptional[bool](jsonValue(`true`), path)
	if err != nil {
		t.Fatalf("decodeOptional unexpected error: %v", err)
	}
	assertEqual(t, "present value", got, true)

	err = decodeOptionalError[bool](jsonValue(`"true"`), path)
	want := "/x: expected boolean, got string"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestDecodeValue(t *testing.T) {
	path := jsontext.Pointer("/x")

	got, err := decodeValue[[]string](jsonValue(`["a","b"]`), path)
	if err != nil {
		t.Fatalf("decodeValue unexpected error: %v", err)
	}
	assertEqual(t, "list", len(got), 2)

	tests := []struct {
		name  string
		want  string
		value jsontext.Value
	}{
		{name: "int given string", value: jsonValue(`"5"`), want: "/x: expected number, got string"},
		{name: "int given fraction", value: jsonValue(`5.5`), want: "/x: expected an integer"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err = decodeValue[int](tt.value, path)
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}

	_, err = decodeValue[[]string](jsonValue(`{}`), path)
	want := "/x: expected array, got object"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestDecodeList(t *testing.T) {
	path := jsontext.Pointer("/x")

	items, err := decodeList[string](jsonValue(`[1,"a",{}]`), path, decodeRawString)
	if err != nil {
		t.Fatalf("decodeList unexpected error: %v", err)
	}
	if len(items) != 3 || items[1] != `"a"` || items[2] != "{}" {
		t.Errorf("unexpected decoded elements: %q", items)
	}

	empty, err := decodeList[string](jsonValue(`[]`), path, decodeRawString)
	if err != nil {
		t.Fatalf("decodeList unexpected error for an empty list: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("expected an empty non-nil list, got %v", empty)
	}

	err = decodeListError[string](jsonValue(`["a",null]`), path)
	want := "/x/1: null is not allowed"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}

	err = decodeListError[string](jsonValue(`{}`), path)
	want = "/x: expected array, got object"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestDecodeValue_NullRejected(t *testing.T) {
	path := jsontext.Pointer("/x")

	for _, decoder := range valueDecoders {
		t.Run("null "+decoder.name, func(t *testing.T) {
			err := decoder.decode(jsonValue(`null`), path)
			want := "/x: null is not allowed"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestDecodeValue_NonObjectsRejected(t *testing.T) {
	path := jsontext.Pointer("/x")

	for _, decoder := range valueDecoders {
		if !decoder.expectsObject {
			continue
		}
		for _, value := range nonObjectValues {
			t.Run(decoder.name+" rejects "+value.name, func(t *testing.T) {
				err := decoder.decode(value.value, path)
				want := "/x: expected a JSON object"
				if err == nil || err.Error() != want {
					t.Fatalf("expected %q, got %v", want, err)
				}
			})
		}
	}
}

func TestDecodeValue_AbsentRequired(t *testing.T) {
	path := jsontext.Pointer("/x")

	for _, decoder := range valueDecoders {
		if !decoder.requiresValue {
			continue
		}
		t.Run("absent "+decoder.name, func(t *testing.T) {
			err := decoder.decode(nil, path)
			want := "/x: missing required member"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}
