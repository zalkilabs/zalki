package pluginfeed

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"

	"github.com/zalkilabs/zalki/internal/statefile"
)

func decodeStreamJSON(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := uniqueStreamValue(decoder, 0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return statefile.ErrInvalidFile
	}
	if err := exactStreamShape(raw, reflect.TypeOf(target).Elem(), 0); err != nil {
		return err
	}
	return statefile.DecodeStrictRecordJSON(raw, target)
}

func uniqueStreamValue(decoder *json.Decoder, depth int) error {
	if depth > 64 {
		return statefile.ErrInvalidFile
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, container := token.(json.Delim)
	if !container {
		return nil
	}
	if delimiter != '{' && delimiter != '[' {
		return statefile.ErrInvalidFile
	}
	keys := map[string]bool{}
	for decoder.More() {
		if delimiter == '{' {
			if err := uniqueStreamKey(decoder, keys); err != nil {
				return err
			}
		}
		if err := uniqueStreamValue(decoder, depth+1); err != nil {
			return err
		}
	}
	end, err := decoder.Token()
	if err != nil || (delimiter == '{' && end != json.Delim('}')) || (delimiter == '[' && end != json.Delim(']')) {
		return statefile.ErrInvalidFile
	}
	return nil
}

func uniqueStreamKey(decoder *json.Decoder, keys map[string]bool) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	key, ok := token.(string)
	if !ok || keys[key] {
		return statefile.ErrInvalidFile
	}
	keys[key] = true
	return nil
}
