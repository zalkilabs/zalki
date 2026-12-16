package pluginfeed

import (
	"bytes"
	"encoding/json"
	"iter"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/zalkilabs/zalki/internal/statefile"
)

func exactStreamShape(raw []byte, kind reflect.Type, depth int) error {
	if depth > 64 {
		return statefile.ErrInvalidFile
	}
	if kind == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	shape := kind.Kind()
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nullableStreamShape(shape)
	}
	if shape == reflect.Pointer {
		return exactStreamShape(raw, kind.Elem(), depth+1)
	}
	if shape == reflect.Struct {
		return exactStreamObject(raw, kind, depth)
	}
	if shape == reflect.Slice || shape == reflect.Array {
		return exactStreamArray(raw, kind.Elem(), depth)
	}
	if shape == reflect.Map {
		return exactStreamMap(raw, kind.Elem(), depth)
	}
	return nil
}

func nullableStreamShape(kind reflect.Kind) error {
	if kind == reflect.Pointer || kind == reflect.Map || kind == reflect.Slice {
		return nil
	}
	return statefile.ErrInvalidFile
}

func exactStreamArray(raw []byte, element reflect.Type, depth int) error {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	return exactStreamChildren(slices.Values(items), element, depth)
}

func exactStreamMap(raw []byte, element reflect.Type, depth int) error {
	var items map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return err
	}
	return exactStreamChildren(maps.Values(items), element, depth)
}

func exactStreamChildren(items iter.Seq[json.RawMessage], element reflect.Type, depth int) error {
	for item := range items {
		if err := exactStreamShape(item, element, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func exactStreamObject(raw []byte, kind reflect.Type, depth int) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return err
	}
	fields := streamObjectFields(kind)
	for name, value := range object {
		if err := exactStreamField(value, name, fields, depth); err != nil {
			return err
		}
	}
	return nil
}

func streamObjectFields(kind reflect.Type) map[string]reflect.StructField {
	fields := map[string]reflect.StructField{}
	for i := 0; i < kind.NumField(); i++ {
		field := kind.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" {
			name = field.Name
		}
		if name != "-" {
			fields[name] = field
		}
	}
	return fields
}

func exactStreamField(value []byte, name string, fields map[string]reflect.StructField, depth int) error {
	field, ok := fields[name]
	if !ok {
		return statefile.ErrInvalidFile
	}
	if name == "sequence" {
		return exactStreamSequence(value)
	}
	return exactStreamShape(value, field.Type, depth+1)
}

func exactStreamSequence(value []byte) error {
	var text string
	if json.Unmarshal(value, &text) != nil {
		return statefile.ErrInvalidFile
	}
	number, err := strconv.ParseUint(text, 10, 64)
	if err != nil || strconv.FormatUint(number, 10) != text {
		return statefile.ErrInvalidFile
	}
	return nil
}
