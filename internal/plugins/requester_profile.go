package plugins

import (
	"bytes"
	"encoding/json"
	"io"
)

func (h *v2Host) requesterProfile(message string, result *v2Result) {
	profile, code := h.feed.ReadRequesterProfileBound(h.ctx, h.binding, message)
	result.Code = code
	if code != "ok" {
		return
	}
	result.Result = map[string]any{"requester": profile}
	if _, err := encodeFrame(v2Reply{Reply: result}); err != nil {
		result.Code, result.Result = "too_large", nil
	}
}

func exactRequesterProfileArgs(raw []byte) bool {
	// Token order proves there is exactly one correctly spelled member, without
	// accepting duplicate keys or the typed decoder's case-folded aliases.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	if token, err := decoder.Token(); err != nil || token != "message" {
		return false
	}
	var message *string
	if err := decoder.Decode(&message); err != nil || message == nil || decoder.More() {
		return false
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

func exactRequesterProfileEnvelope(raw []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		key, ok := token.(string)
		if !ok || seen[key] || (key != "op" && key != "request_id" && key != "args") {
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return false
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || len(seen) != 3 {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}
