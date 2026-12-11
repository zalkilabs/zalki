package grok

import (
	"encoding/json"
	"testing"
)

func TestCorrectionR5NumericStartWithoutExactOSComparisonIsUnknown(t *testing.T) {
	if nativeStartMatches(json.RawMessage(`1733920439123456`), "boot-id:400") {
		t.Fatal("a current OS fingerprint did not match the native start value")
	}
	if nativeStartMatches(nil, "1733920439.123456") {
		t.Fatal("missing native start supplied positive owner proof")
	}
}
