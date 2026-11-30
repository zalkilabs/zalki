package install

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"testing"
)

// wantedFor decodes JSON the way the installer does, so a test can state the
// data a file has to hold after the change.
func wantedFor(t *testing.T, text string) []byte {
	t.Helper()
	var value any
	if err := decodeSettings([]byte(text), &value); err != nil {
		t.Fatal(err)
	}
	out, err := encodeSettings(value.(map[string]any))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPreserveFormatLeavesAFileWhoseDataIsAsWantedAlone(t *testing.T) {
	before := "{\n\t\"z\": 1.50,\n\t\"a\": [3, 2,1],\n\t\"m\": {\"y\": null, \"x\": \"\\u0026 é\"}}"
	wanted := wantedFor(t, `{"a":[3,2,1],"m":{"x":"& é","y":null},"z":1.5}`)
	if got := preserveFormat([]byte(before), wanted); string(got) != before {
		t.Fatalf("a file with the wanted data was rewritten:\n%s", got)
	}
}

func TestPreserveFormatEditsOnlyWhatChanges(t *testing.T) {
	for _, test := range []struct{ name, before, wanted, want string }{
		{"a new key in an unsorted object goes to the end",
			`{"z":1,"a":2}`, `{"a":2,"z":1,"n":3}`, `{"z":1,"a":2,"n":3}`},
		{"a new key in a sorted object goes to its place",
			`{"a":1,"c":3}`, `{"a":1,"b":2,"c":3}`, `{"a":1,"b":2,"c":3}`},
		{"a new key at the end of a sorted object",
			`{"a":1,"b":2}`, `{"a":1,"b":2,"c":3}`, `{"a":1,"b":2,"c":3}`},
		{"a new key in a multi-line object keeps its indent",
			"{\n    \"z\": 1,\n    \"a\": 2\n}", `{"a":2,"z":1,"n":{"k":[1]}}`, "{\n    \"z\": 1,\n    \"a\": 2,\n    \"n\": {\n        \"k\": [\n            1\n        ]\n    }\n}"},
		{"a new key in a tab-indented object",
			"{\n\t\"b\": 1\n}", `{"b":1,"a":2}`, "{\n\t\"a\": 2,\n\t\"b\": 1\n}"},
		{"the first member removed",
			"{\n  \"a\": 1,\n  \"b\": 2,\n  \"c\": 3\n}", `{"b":2,"c":3}`, "{\n  \"b\": 2,\n  \"c\": 3\n}"},
		{"a middle member removed",
			"{\n  \"a\": 1,\n  \"b\": 2,\n  \"c\": 3\n}", `{"a":1,"c":3}`, "{\n  \"a\": 1,\n  \"c\": 3\n}"},
		{"the last members removed",
			"{\n  \"a\": 1,\n  \"b\": 2,\n  \"c\": 3\n}", `{"a":1}`, "{\n  \"a\": 1\n}"},
		{"all members removed",
			"{\n  \"a\": 1\n}", `{}`, "{}"},
		{"a value changed in place",
			`{"b":[1,2],"a":{"x":1,"y":2}}`, `{"b":[1,2],"a":{"x":1,"y":3}}`, `{"b":[1,2],"a":{"x":1,"y":3}}`},
		{"a number keeps its spelling when it does not change",
			`{"n":1.50,"m":1e3,"k":0}`, `{"n":1.50,"m":1e3,"k":5}`, `{"n":1.50,"m":1e3,"k":5}`},
		{"an element appended to an array",
			"{\n  \"h\": [\n    1\n  ]\n}", `{"h":[1,2]}`, "{\n  \"h\": [\n    1,\n    2\n  ]\n}"},
		{"an element removed from an array",
			`{"h":[1,2,3]}`, `{"h":[1,3]}`, `{"h":[1,3]}`},
		{"the last element removed from an array",
			`{"h":[1,2,3]}`, `{"h":[1,2]}`, `{"h":[1,2]}`},
		{"an array emptied",
			`{"h":[1,2],"k":1}`, `{"h":[],"k":1}`, `{"h":[],"k":1}`},
		{"an array element changed",
			`{"h":[{"b":1,"a":2},{"c":3}]}`, `{"h":[{"a":2,"b":1},{"c":4}]}`, `{"h":[{"b":1,"a":2},{"c":4}]}`},
		{"a type change replaces the value",
			`{"a":{"x":1},"b":2}`, `{"a":"text","b":2}`, `{"a":"text","b":2}`},
		{"an empty object gets members",
			`{"h":{},"k":1}`, `{"h":{"a":1},"k":1}`, `{"h":{"a":1},"k":1}`},
		{"a Zalki element before a user element: the user element keeps its text",
			`{"h":[{"c":0},{"z":1,"a":2}]}`, `{"h":[{"a":2,"z":1},{"c":9}]}`, `{"h":[{"z":1,"a":2},{"c":9}]}`},
		{"a Zalki element before a user element in a multi-line file",
			"{\n  \"h\": [\n    {\n      \"c\": 0\n    },\n    {\n      \"z\": 1,\n      \"a\": 2\n    }\n  ]\n}", `{"h":[{"a":2,"z":1},{"c":9}]}`,
			"{\n  \"h\": [\n    {\n      \"z\": 1,\n      \"a\": 2\n    },\n    {\n      \"c\": 9\n    }\n  ]\n}"},
		{"a Zalki element between two user elements is replaced and the user elements keep their text",
			`{"h":[{"u":1,"a":0},{"c":0},{"v":1,"b":0}]}`, `{"h":[{"a":0,"u":1},{"b":0,"v":1},{"c":9}]}`, `{"h":[{"u":1,"a":0},{"v":1,"b":0},{"c":9}]}`},
		{"a new element before an equal one is not cut and appended",
			`{"h":[{"b":1,"a":2}]}`, `{"h":[{"n":1},{"a":2,"b":1}]}`, `{"h":[{"n":1},{"a":2,"b":1}]}`},
		{"a new element before an equal one keeps the file layout",
			"{\n\t\"h\": [\n\t\t{\"b\":1,\"a\":2}\n\t],\n\t\"version\": 1.50\n}\n",
			`{"h":[{"n":1},{"a":2,"b":1}],"version":1.5}`,
			"{\n\t\"h\": [\n\t\t{\n\t\t\t\"n\": 1\n\t\t},\n\t\t{\n\t\t\t\"a\": 2,\n\t\t\t\"b\": 1\n\t\t}\n\t],\n\t\"version\": 1.50\n}\n"},
		{"a file with CRLF line endings gets CRLF in the new text",
			"{\r\n  \"a\": 1\r\n}", `{"a":1,"b":{"x":1}}`, "{\r\n  \"a\": 1,\r\n  \"b\": {\r\n    \"x\": 1\r\n  }\r\n}"},
		{"a key removed and another added rewrites that object only",
			`{"keep":{"z":1,"a":2},"o":{"old":1}}`, `{"keep":{"z":1,"a":2},"o":{"new":1}}`, `{"keep":{"z":1,"a":2},"o":{"new":1}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := string(preserveFormat([]byte(test.before), wantedFor(t, test.wanted)))
			var gotData, wantData any
			if decodeSettings([]byte(got), &gotData) != nil || decodeSettings([]byte(test.wanted), &wantData) != nil || !equalJSON(gotData, wantData) {
				t.Fatalf("the result does not hold the wanted data:\n%s", got)
			}
			if got != test.want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, test.want)
			}
		})
	}
}

func TestPreserveFormatFallsBackToTheWantedBytes(t *testing.T) {
	wanted := wantedFor(t, `{"a":1}`)
	for _, before := range []string{"", "   ", "{not json", "[1,2]", `{"a":1} {"b":2}`} {
		if got := preserveFormat([]byte(before), wanted); !bytes.Equal(got, wanted) {
			t.Errorf("before %q: got %q, want the wanted bytes", before, got)
		}
	}
}

// Whatever the change, the result holds exactly the wanted data, and members
// that did not change keep their text.
func TestPreserveFormatProperty(t *testing.T) {
	random := rand.New(rand.NewSource(187))
	for round := range 400 {
		original := randomObject(random, 3)
		layout := []string{"", "  ", "\t", "    "}[random.Intn(4)]
		var before []byte
		if layout == "" {
			before, _ = json.Marshal(original)
		} else {
			before, _ = json.MarshalIndent(original, "", layout)
		}
		next := mutate(random, original)
		wanted, err := encodeSettings(next)
		if err != nil {
			t.Fatal(err)
		}
		got := preserveFormat(before, wanted)
		var gotData, wantData any
		if decodeSettings(got, &gotData) != nil || decodeSettings(wanted, &wantData) != nil || !equalJSON(gotData, wantData) {
			t.Fatalf("round %d: wrong data\nbefore: %s\nwanted: %s\ngot: %s", round, before, wanted, got)
		}
		checkUnchangedMembersKept(t, round, original, next, got, layout)
	}
}

// checkUnchangedMembersKept: a member whose data did not change is still in the
// result as its key and a colon (and a space in an indented file).
func checkUnchangedMembersKept(t *testing.T, round int, original, next map[string]any, got []byte, layout string) {
	t.Helper()
	for key, value := range original {
		if next[key] == nil || !equalJSON(value, next[key]) {
			continue
		}
		text, _ := json.Marshal(key)
		member := string(text) + ":"
		if layout != "" {
			member += " "
		}
		if !strings.Contains(string(got), member) {
			t.Fatalf("round %d: member %q is not in the result\ngot: %s", round, key, got)
		}
	}
}

func randomObject(random *rand.Rand, depth int) map[string]any {
	object := map[string]any{}
	for i := range random.Intn(5) {
		object[fmt.Sprintf("k%c%d", 'a'+random.Intn(6), i)] = randomValue(random, depth-1)
	}
	return object
}

func randomValue(random *rand.Rand, depth int) any {
	choice := random.Intn(6)
	if depth <= 0 && choice >= 4 {
		choice = random.Intn(4)
	}
	switch choice {
	case 0:
		return json.Number(strconv.Itoa(random.Intn(100)))
	case 1:
		return fmt.Sprintf("text %d & <>", random.Intn(10))
	case 2:
		return random.Intn(2) == 0
	case 3:
		return nil
	case 4:
		return randomObject(random, depth)
	}
	array := []any{}
	for range random.Intn(4) {
		array = append(array, randomValue(random, depth-1))
	}
	return array
}

// mutate returns a changed copy: keys added, removed, values replaced, array
// elements added or removed, now and then inside nested values.
func mutate(random *rand.Rand, object map[string]any) map[string]any {
	next := map[string]any{}
	for key, value := range object {
		next[key] = value
	}
	for range 1 + random.Intn(3) {
		keys := make([]string, 0, len(next))
		for key := range next {
			keys = append(keys, key)
		}
		switch action := random.Intn(5); {
		case action == 0 || len(keys) == 0:
			next[fmt.Sprintf("new%d", random.Intn(4))] = randomValue(random, 2)
		case action == 1:
			delete(next, keys[random.Intn(len(keys))])
		case action == 2:
			next[keys[random.Intn(len(keys))]] = randomValue(random, 2)
		default:
			key := keys[random.Intn(len(keys))]
			switch inner := next[key].(type) {
			case map[string]any:
				next[key] = mutate(random, inner)
			case []any:
				if len(inner) > 0 && random.Intn(2) == 0 {
					next[key] = append([]any{}, inner[:len(inner)-1]...)
				} else {
					next[key] = append(append([]any{}, inner...), randomValue(random, 1))
				}
			}
		}
	}
	return next
}

// The last guard: edits that would leave broken JSON, or other data than wanted,
// are refused, so the caller writes the whole wanted file instead.
func TestEditsThatGiveOtherDataAreRefused(t *testing.T) {
	before := []byte(`{"a": 1, "b": [1, 2]}`)
	var next any
	if err := decodeSettings([]byte(`{"a":1,"b":[1,2,3]}`), &next); err != nil {
		t.Fatal(err)
	}
	good := []jsonEdit{{start: len(`{"a": 1, "b": [1, 2`), end: len(`{"a": 1, "b": [1, 2`), text: ", 3"}}
	if out, ok := applyChecked(before, good, next); !ok || string(out) != `{"a": 1, "b": [1, 2, 3]}` {
		t.Fatalf("the right edit: %q, %v", out, ok)
	}
	for name, edits := range map[string][]jsonEdit{
		"another value":    {{start: len(`{"a": 1, "b": [1, 2`), end: len(`{"a": 1, "b": [1, 2`), text: ", 4"}},
		"broken JSON":      {{start: len(`{"a": 1, "b": [1, 2`), end: len(`{"a": 1, "b": [1, 2`), text: ", 3,"}},
		"a lost key":       {{start: 1, end: len(`{"a": 1, `)}, {start: len(`{"a": 1, "b": [1, 2`), end: len(`{"a": 1, "b": [1, 2`), text: ", 3"}},
		"overlapping edit": {{start: 2, end: 6}, {start: 4, end: 8}},
		"outside the file": {{start: 3, end: 999}},
	} {
		if out, ok := applyChecked(before, edits, next); ok {
			t.Errorf("%s: accepted, result %q", name, out)
		}
	}
}
