package pluginfeed

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

type streamJSONSeed struct {
	Count int  `json:"count"`
	Flag  bool `json:"flag"`
}

type streamJSONContainers struct {
	Default string
	Ignored string          `json:"-"`
	Pointer *int            `json:"pointer"`
	Slice   []int           `json:"slice"`
	Map     map[string]int  `json:"map"`
	Array   [1]int          `json:"array"`
	Raw     json.RawMessage `json:"raw"`
}

type streamJSONCase struct {
	name, raw, errorKind string
	newTarget            func() any
	want                 any
}

func TestStreamJSONStrictCompatibility(t *testing.T) {
	for _, group := range [][]streamJSONCase{streamSeedCases(), streamContainerCases(), streamSequenceCases(), streamDepthCases(), streamWireCases()} {
		for _, tc := range group {
			t.Run(tc.name, func(t *testing.T) { checkStreamJSONCase(t, tc) })
		}
	}
	t.Run("shape-depth", checkStreamShapeDepthBoundary)
}

func streamSeedCases() []streamJSONCase {
	seed := func() any { return &streamJSONSeed{Count: 3, Flag: true} }
	unchanged := &streamJSONSeed{Count: 3, Flag: true}
	return []streamJSONCase{
		{"valid", `{"count":7,"flag":false}`, "", seed, &streamJSONSeed{Count: 7}},
		{"missing-fields", `{}`, "", seed, unchanged},
		{"trailing-space", "{\"count\":7} \n\t", "", seed, &streamJSONSeed{Count: 7, Flag: true}},
		{"syntax-before-target", `!`, "syntax", seed, unchanged},
		{"second-value-before-target", `{"count":7}{}`, "invalid", seed, unchanged},
		{"duplicate-before-target", `{"count":7,"count":8}`, "invalid", seed, unchanged},
		{"escaped-duplicate-before-target", `{"count":7,"\u0063ount":8}`, "invalid", seed, unchanged},
		{"unfinished-object-before-target", `{"count":7`, "invalid", seed, unchanged},
		{"unknown-before-target", `{"count":7,"unknown":0}`, "invalid", seed, unchanged},
		{"case-is-exact", `{"Count":7}`, "invalid", seed, unchanged},
		{"null-scalar-before-target", `{"count":null}`, "invalid", seed, unchanged},
		{"null-root-before-target", `null`, "invalid", seed, unchanged},
		{"shape-type-before-target", `[1]`, "type", seed, unchanged},
		{"typed-only-partial-target", `{"count":7,"flag":"wrong"}`, "type", seed, &streamJSONSeed{Count: 7, Flag: true}},
		{"numeric-exponent-is-not-an-int", `{"count":1e0}`, "type", seed, unchanged},
	}
}

func streamContainerSeed() any {
	value := 7
	return &streamJSONContainers{Default: "seed", Ignored: "kept", Pointer: &value, Slice: []int{7}, Map: map[string]int{"old": 7}, Array: [1]int{7}, Raw: json.RawMessage(`"seed"`)}
}

func streamContainerCases() []streamJSONCase {
	nulls := streamContainerSeed().(*streamJSONContainers)
	nulls.Pointer, nulls.Slice, nulls.Map = nil, nil, nil
	defaults := streamContainerSeed().(*streamJSONContainers)
	defaults.Default = "changed"
	raw := streamContainerSeed().(*streamJSONContainers)
	raw.Raw = json.RawMessage(`{"unclassified":true}`)
	rawNull := streamContainerSeed().(*streamJSONContainers)
	rawNull.Raw = json.RawMessage(`null`)
	return []streamJSONCase{
		{"nullable-containers", `{"pointer":null,"slice":null,"map":null}`, "", streamContainerSeed, nulls},
		{"default-Go-field-name", `{"Default":"changed"}`, "", streamContainerSeed, defaults},
		{"ignored-field-is-unknown", `{"Ignored":"changed"}`, "invalid", streamContainerSeed, streamContainerSeed()},
		{"null-array-is-refused", `{"array":null}`, "invalid", streamContainerSeed, streamContainerSeed()},
		{"null-array-element-is-refused", `{"slice":[1,null]}`, "invalid", streamContainerSeed, streamContainerSeed()},
		{"null-map-value-is-refused", `{"map":{"bad":null}}`, "invalid", streamContainerSeed, streamContainerSeed()},
		{"RawMessage-retains-shape-exemption", `{"raw":{"unclassified":true}}`, "", streamContainerSeed, raw},
		{"RawMessage-retains-null", `{"raw":null}`, "", streamContainerSeed, rawNull},
		{"RawMessage-still-checks-duplicates", `{"raw":{"x":1,"x":2}}`, "invalid", streamContainerSeed, streamContainerSeed()},
	}
}

func streamSequenceCases() []streamJSONCase {
	seed := func() any { return &pluginPosition{Sequence: 11} }
	cases := make([]streamJSONCase, 0, 10)
	cases = append(cases,
		streamJSONCase{"sequence-zero", `{"sequence":"0"}`, "", seed, &pluginPosition{}},
		streamJSONCase{"sequence-max", `{"sequence":"18446744073709551615"}`, "", seed, &pluginPosition{Sequence: ^uint64(0)}},
	)
	for name, raw := range map[string]string{"number": `1`, "null": `null`, "leading-zero": `"01"`, "plus": `"+1"`, "negative": `"-1"`, "exponent": `"1e2"`, "overflow": `"18446744073709551616"`} {
		cases = append(cases, streamJSONCase{"sequence-" + name, `{"sequence":` + raw + `}`, "invalid", seed, &pluginPosition{Sequence: 11}})
	}
	mapSeed := func() any { value := map[string]string{"kept": "value"}; return &value }
	want := map[string]string{"kept": "value", "sequence": "01"}
	return append(cases, streamJSONCase{"map-key-sequence-is-ordinary", `{"sequence":"01"}`, "", mapSeed, &want})
}

func streamDepthCases() []streamJSONCase {
	seed := func() any { value := json.RawMessage(`"seed"`); return &value }
	valid := json.RawMessage(strings.Repeat("[", 64) + "0" + strings.Repeat("]", 64))
	invalid := strings.Repeat("[", 65) + "0" + strings.Repeat("]", 65)
	want := json.RawMessage(`"seed"`)
	return []streamJSONCase{{"token-depth-64", string(valid), "", seed, &valid}, {"token-depth-65", invalid, "invalid", seed, &want}}
}

func streamWireCases() []streamJSONCase {
	frame := func() any { return &streamFrame{Gap: "seed"} }
	row := func() any { return &streamWireRow{Name: "seed"} }
	return []streamJSONCase{
		{"frame-gap", `{"gap":"enabled"}`, "", frame, &streamFrame{Gap: "enabled"}},
		{"frame-nested-null", `{"event":null}`, "", frame, &streamFrame{Gap: "seed"}},
		{"frame-nested-unknown", `{"event":{"owner":"private"}}`, "invalid", frame, &streamFrame{Gap: "seed"}},
		{"frame-nested-duplicate", `{"event":{"id":"a","id":"b"}}`, "invalid", frame, &streamFrame{Gap: "seed"}},
		{"wire-row", `{"name":"changed","muted":true}`, "", row, &streamWireRow{Name: "changed", Muted: true}},
		{"wire-row-null-bool", `{"muted":null}`, "invalid", row, &streamWireRow{Name: "seed"}},
	}
}

func checkStreamJSONCase(t *testing.T, tc streamJSONCase) {
	t.Helper()
	target := tc.newTarget()
	err := decodeStreamJSON([]byte(tc.raw), target)
	checkStreamJSONError(t, tc.errorKind, err)
	if !reflect.DeepEqual(target, tc.want) {
		t.Fatalf("decoded target changed: got %#v, want %#v", target, tc.want)
	}
	body, marshalErr := json.Marshal(target)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	t.Logf("result=%s error=%T:%v", body, err, err)
}

func checkStreamJSONError(t *testing.T, kind string, err error) {
	t.Helper()
	var syntax *json.SyntaxError
	var mismatch *json.UnmarshalTypeError
	valid := map[string]bool{"": err == nil, "invalid": errors.Is(err, statefile.ErrInvalidFile), "syntax": errors.As(err, &syntax), "type": errors.As(err, &mismatch)}
	if !valid[kind] {
		t.Fatalf("decoder error: got %T %v, want %q", err, err, kind)
	}
}

func checkStreamShapeDepthBoundary(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name, raw string
		kind      reflect.Type
		depth     int
		wantError bool
	}{
		{"sequence-spends-no-child-depth", `{"sequence":"0"}`, reflect.TypeFor[pluginPosition](), 64, false},
		{"regular-field-spends-child-depth", `{"epoch":"x"}`, reflect.TypeFor[pluginPosition](), 64, true},
		{"unknown-sequence-is-not-special", `{"sequence":"0"}`, reflect.TypeFor[streamJSONSeed](), 0, true},
		{"map-sequence-spends-child-depth", `{"sequence":"0"}`, reflect.TypeFor[map[string]string](), 64, true},
		{"RawMessage-at-depth-64", `0`, reflect.TypeFor[json.RawMessage](), 64, false},
		{"depth-precedes-RawMessage", `0`, reflect.TypeFor[json.RawMessage](), 65, true},
		{"pointer-spends-child-depth", `0`, reflect.TypeFor[*int](), 64, true},
		{"pointer-at-depth-63", `0`, reflect.TypeFor[*int](), 63, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := exactStreamShape([]byte(tc.raw), tc.kind, tc.depth)
			if (err != nil) != tc.wantError || (tc.wantError && !errors.Is(err, statefile.ErrInvalidFile)) {
				t.Fatalf("shape depth result: %v; want refusal %v", err, tc.wantError)
			}
		})
	}
}

func TestStreamStateDecodeAndValidationRemainSeparate(t *testing.T) {
	for _, kind := range []string{"valid", "stale-caches", "stale-unknown", "stale-null-bool", "stale-typed-bool", "duplicate", "malformed", "invalid-identity", "invalid-history", "nullable-caches"} {
		t.Run(kind, func(t *testing.T) { checkStreamStateDecodeBoundary(t, kind) })
	}
}

func streamStateDecodeFixture(t *testing.T) pluginStreamState {
	t.Helper()
	var state pluginStreamState
	if err := decodeStreamJSON(rc8Bytes(t, "demo.feed-state.json"), &state); err != nil {
		t.Fatal(err)
	}
	state.Pending = nil
	for id, row := range state.Rows {
		state.Seen = []streamMessageSeen{{ID: rc8PluginID, From: id, To: "plugin:" + rc8PluginID, Guards: map[string]streamDependency{id: {Guard: row.Guard, Class: row.Class}}, Position: row.Floor, Status: model.StatusSubmitted}}
	}
	if len(state.Rows) != 1 || len(state.Seen) != 1 || len(state.States) != 1 {
		t.Fatal("checkpoint fixture must retain one positive row and both evidence caches")
	}
	return state
}

func streamStateDecodeVariant(t *testing.T, kind string) []byte {
	t.Helper()
	state := streamStateDecodeFixture(t)
	if strings.HasPrefix(kind, "stale-") {
		stale := state.Seen[0]
		stale.From = "invalid-address"
		state.Seen = append(state.Seen, stale)
		state.States["missing-row"] = streamSessionSeen{Retired: true}
	}
	switch kind {
	case "invalid-identity":
		state.Installation = "invalid"
	case "invalid-history":
		state.LastGap = "unknown-gap"
	case "nullable-caches":
		state.Rows, state.RowOrder, state.States, state.Seen = nil, nil, nil, nil
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if kind == "duplicate" {
		return append([]byte(`{"backoff":0,`), raw[1:]...)
	}
	if kind == "malformed" {
		return []byte("!")
	}
	if kind == "stale-unknown" || kind == "stale-null-bool" || kind == "stale-typed-bool" {
		return poisonStaleStreamCache(t, raw, kind)
	}
	return raw
}

func poisonStaleStreamCache(t *testing.T, raw []byte, kind string) []byte {
	t.Helper()
	var object map[string]json.RawMessage
	var seen []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(object["seen"], &seen); err != nil || len(seen) != 2 {
		t.Fatal("stale cache fixture missing", err)
	}
	field, value := "unknown", json.RawMessage(`true`)
	if kind != "stale-unknown" {
		field, value = "held", json.RawMessage(`null`)
	}
	if kind == "stale-typed-bool" {
		value = json.RawMessage(`"wrong"`)
	}
	seen[1][field] = value
	var err error
	object["seen"], err = json.Marshal(seen)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func checkStreamStateDecodeBoundary(t *testing.T, kind string) {
	t.Helper()
	files := rc8PluginRoot(t)
	raw := streamStateDecodeVariant(t, kind)
	if err := os.WriteFile(files.streamPath(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	state, exists, err := files.loadStreamState(newStreamBudget(t.Context()))
	wantSuccess := kind == "valid" || kind == "stale-caches" || kind == "nullable-caches"
	if exists != wantSuccess || (err == nil) != wantSuccess {
		t.Fatalf("checkpoint load %s: exists=%v error=%v", kind, exists, err)
	}
	if !wantSuccess {
		errorKind := "invalid"
		if kind == "stale-typed-bool" {
			errorKind = "type"
			if len(state.Seen) != 2 || len(state.States) != 2 {
				t.Fatal("typed refusal passed through cache sanitation")
			}
		}
		if kind == "malformed" {
			errorKind = "syntax"
		}
		checkStreamJSONError(t, errorKind, err)
	} else {
		checkStreamStateEvidence(t, kind, state)
	}
	got, readErr := os.ReadFile(files.streamPath())
	if readErr != nil || !bytes.Equal(got, raw) {
		t.Fatal("checkpoint read rewrote stored bytes", readErr)
	}
	t.Logf("exists=%v error=%T:%v", exists, err, err)
}

func checkStreamStateEvidence(t *testing.T, kind string, state pluginStreamState) {
	t.Helper()
	if kind == "nullable-caches" {
		if state.Rows == nil || state.States == nil || state.Seen != nil || len(state.Rows) != 0 || len(state.States) != 0 {
			t.Fatal("nullable cache normalization changed")
		}
		return
	}
	if len(state.Rows) != 1 || len(state.States) != 1 || len(state.Seen) != 1 || state.Seen[0].From == "invalid-address" {
		t.Fatal("sanitation lost valid evidence or retained stale cache")
	}
}
