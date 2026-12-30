package config

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"
)

func isAbsent(value jsontext.Value) bool {
	return len(value) == 0
}

func isAbsentOrNull(value jsontext.Value) bool {
	return isAbsent(value) || value.Kind() == jsontext.KindNull
}

func checkObjectKind(value jsontext.Value, path jsontext.Pointer) error {
	switch value.Kind() {
	case jsontext.KindBeginObject:
		return nil
	case jsontext.KindNull:
		return invalidAt(path, "null is not allowed")
	default:
		return invalidAt(path, "expected a JSON object")
	}
}

func decodeObject[T any](value jsontext.Value, path jsontext.Pointer) (T, error) {
	var object T
	switch value.Kind() {
	case jsontext.KindBeginObject, jsontext.KindInvalid:
	case jsontext.KindNull:
		return object, invalidAt(path, "null is not allowed")
	default:
		return object, invalidAt(path, "expected a JSON object")
	}
	if err := json.Unmarshal(value, &object, strictDecodeOptions...); err != nil {
		return object, translateDecodeError(path, err)
	}
	return object, nil
}

func decodeRequired[T any](value jsontext.Value, path jsontext.Pointer) (T, error) {
	if isAbsent(value) {
		var zero T
		return zero, invalidAt(path, "missing required member")
	}
	if value.Kind() == jsontext.KindNull {
		var zero T
		return zero, invalidAt(path, "null is not allowed")
	}
	return decodeValue[T](value, path)
}

func decodeOptional[T any](value jsontext.Value, path jsontext.Pointer) (T, error) {
	if isAbsent(value) {
		var zero T
		return zero, nil
	}
	return decodeRequired[T](value, path)
}

func decodeValue[T any](value jsontext.Value, path jsontext.Pointer) (T, error) {
	var target T
	if err := json.Unmarshal(value, &target); err != nil {
		return target, translateDecodeError(path, err)
	}
	return target, nil
}

func decodeList[T any](value jsontext.Value, path jsontext.Pointer, decode func(jsontext.Value, jsontext.Pointer) (T, error)) ([]T, error) {
	if isAbsent(value) {
		return nil, invalidAt(path, "missing required member")
	}
	if value.Kind() == jsontext.KindNull {
		return nil, invalidAt(path, "null is not allowed")
	}
	var elements []jsontext.Value
	if err := json.Unmarshal(value, &elements); err != nil {
		return nil, translateDecodeError(path, err)
	}
	items := make([]T, 0, len(elements))
	for i, element := range elements {
		item, err := decode(element, path.AppendToken(strconv.Itoa(i)))
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}
