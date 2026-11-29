package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// This file keeps a client's own formatting when the installer changes a JSON
// settings file. The planner builds the wanted file as data (its keys end up
// sorted); preserveFormat turns that into small edits of the file the client
// wrote, so the order of the client's keys, its indentation and its line breaks
// stay as they were, and a file whose data does not change is not touched at all.

// preserveFormat returns the bytes of the file after the change from before to
// the data of wanted. When the data is equal it returns before itself. Edits touch
// only what differs; if they cannot be made, or do not give wanted back, it
// returns wanted as it is. If an object repeats a key, every copy gets the
// wanted value (parsers read the last one).
func preserveFormat(before, wanted []byte) []byte {
	if len(bytes.TrimSpace(before)) == 0 {
		return wanted
	}
	var old, next any
	if decodeSettings(before, &old) != nil || decodeSettings(wanted, &next) != nil {
		return wanted
	}
	if equalJSON(old, next) {
		return before
	}
	root, err := parseJSONTree(before)
	if err != nil || root.kind != 'o' {
		return wanted
	}
	style := jsonStyle{data: before, unit: indentUnit(before), multiline: bytes.IndexByte(bytes.TrimSpace(before), '\n') >= 0}
	edits, ok := style.patch(root, next)
	if !ok {
		return wanted
	}
	if bytes.Contains(before, []byte("\r\n")) {
		// New text is JSON whose only raw line breaks are ours; the file's own ending is CRLF.
		for i := range edits {
			edits[i].text = strings.ReplaceAll(edits[i].text, "\n", "\r\n")
		}
	}
	if out, ok := applyChecked(before, edits, next); ok {
		return out
	}
	return wanted
}

// applyChecked applies the edits and reports false unless the result is valid
// JSON that holds exactly the data next. This is the last guard against an edit
// that corrupts the file.
func applyChecked(before []byte, edits []jsonEdit, next any) ([]byte, bool) {
	out, err := applyJSONEdits(before, edits)
	if err != nil {
		return nil, false
	}
	var got any
	if decodeSettings(out, &got) != nil || !equalJSON(got, next) {
		return nil, false
	}
	return out, true
}

// jsonNode is a value of the file with the byte range it occupies.
type jsonNode struct {
	kind       byte // 'o' object, 'a' array, 'v' string, number or literal
	start, end int
	members    []jsonMember
	elems      []*jsonNode
}

type jsonMember struct {
	key   string
	start int // the opening quote of the key
	value *jsonNode
}

type jsonEdit struct {
	start, end int
	text       string
}

type jsonParser struct {
	data []byte
	i    int
}

func parseJSONTree(data []byte) (*jsonNode, error) {
	p := &jsonParser{data: data}
	p.skipSpace()
	node, err := p.value()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.i != len(data) {
		return nil, errors.New("content after the JSON value")
	}
	return node, nil
}

func (p *jsonParser) skipSpace() {
	for p.i < len(p.data) && strings.IndexByte(" \t\r\n", p.data[p.i]) >= 0 {
		p.i++
	}
}

func (p *jsonParser) value() (*jsonNode, error) {
	if p.i >= len(p.data) {
		return nil, errors.New("unexpected end")
	}
	switch p.data[p.i] {
	case '{':
		return p.object()
	case '[':
		return p.array()
	case '"':
		start := p.i
		if _, err := p.str(); err != nil {
			return nil, err
		}
		return &jsonNode{kind: 'v', start: start, end: p.i}, nil
	}
	start := p.i
	for p.i < len(p.data) && strings.IndexByte(",]} \t\r\n", p.data[p.i]) < 0 {
		p.i++
	}
	if p.i == start {
		return nil, errors.New("unexpected character")
	}
	return &jsonNode{kind: 'v', start: start, end: p.i}, nil
}

// str reads a string starting at the opening quote and returns its value.
func (p *jsonParser) str() (string, error) {
	start := p.i
	p.i++
	for p.i < len(p.data) {
		switch p.data[p.i] {
		case '\\':
			p.i += 2
			continue
		case '"':
			p.i++
			var s string
			err := json.Unmarshal(p.data[start:p.i], &s)
			return s, err
		}
		p.i++
	}
	return "", errors.New("unterminated string")
}

func (p *jsonParser) object() (*jsonNode, error) {
	node := &jsonNode{kind: 'o', start: p.i}
	p.i++
	for {
		p.skipSpace()
		if p.i >= len(p.data) {
			return nil, errors.New("unterminated object")
		}
		if p.data[p.i] == '}' {
			p.i++
			node.end = p.i
			return node, nil
		}
		if len(node.members) > 0 {
			if p.data[p.i] != ',' {
				return nil, errors.New("expected a comma")
			}
			p.i++
			p.skipSpace()
		}
		if p.i >= len(p.data) || p.data[p.i] != '"' {
			return nil, errors.New("expected a key")
		}
		member := jsonMember{start: p.i}
		key, err := p.str()
		if err != nil {
			return nil, err
		}
		member.key = key
		p.skipSpace()
		if p.i >= len(p.data) || p.data[p.i] != ':' {
			return nil, errors.New("expected a colon")
		}
		p.i++
		p.skipSpace()
		if member.value, err = p.value(); err != nil {
			return nil, err
		}
		node.members = append(node.members, member)
	}
}

func (p *jsonParser) array() (*jsonNode, error) {
	node := &jsonNode{kind: 'a', start: p.i}
	p.i++
	for {
		p.skipSpace()
		if p.i >= len(p.data) {
			return nil, errors.New("unterminated array")
		}
		if p.data[p.i] == ']' {
			p.i++
			node.end = p.i
			return node, nil
		}
		if len(node.elems) > 0 {
			if p.data[p.i] != ',' {
				return nil, errors.New("expected a comma")
			}
			p.i++
			p.skipSpace()
		}
		elem, err := p.value()
		if err != nil {
			return nil, err
		}
		node.elems = append(node.elems, elem)
	}
}

// jsonStyle holds what the edits need to write new text in the style of the file.
type jsonStyle struct {
	data []byte
	unit string
	// multiline says whether the file has more than one line; a compact file gets compact text.
	multiline bool
}

// indentUnit is the indentation of the first indented line of the file.
func indentUnit(data []byte) string {
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed != "" && len(trimmed) < len(line) {
			if line[0] == '\t' {
				return "\t"
			}
			return line[:len(line)-len(trimmed)]
		}
	}
	return "  "
}

// lineIndent is the whitespace that starts the line holding the position.
func (s jsonStyle) lineIndent(pos int) string {
	begin := bytes.LastIndexByte(s.data[:pos], '\n') + 1
	end := begin
	for end < pos && (s.data[end] == ' ' || s.data[end] == '\t') {
		end++
	}
	return string(s.data[begin:end])
}

// text writes a value as JSON, indented from prefix, with sorted keys.
func (s jsonStyle) text(value any, prefix string) string {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent(prefix, s.unit)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimRight(b.String(), "\n")
}

func (s jsonStyle) compact(value any) string {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimRight(b.String(), "\n")
}

func (s jsonStyle) replace(n *jsonNode, value any) []jsonEdit {
	text := s.compact(value)
	if s.multiline {
		text = s.text(value, s.lineIndent(n.start))
	}
	return []jsonEdit{{start: n.start, end: n.end, text: text}}
}

// patch returns the edits that change the node into the wanted data. ok is false
// when the data has a shape the edits cannot reach.
func (s jsonStyle) patch(n *jsonNode, wanted any) ([]jsonEdit, bool) {
	var old any
	if decodeSettings(s.data[n.start:n.end], &old) != nil {
		return nil, false
	}
	if equalJSON(old, wanted) {
		return nil, true
	}
	switch value := wanted.(type) {
	case map[string]any:
		if n.kind == 'o' {
			return s.patchObject(n, value)
		}
	case []any:
		if n.kind == 'a' {
			return s.patchArray(n, value)
		}
	}
	return s.replace(n, wanted), true
}

func (s jsonStyle) patchObject(n *jsonNode, wanted map[string]any) ([]jsonEdit, bool) {
	var edits []jsonEdit
	var deleted []int
	have := map[string]bool{}
	for i, member := range n.members {
		have[member.key] = true
		value, present := wanted[member.key]
		if !present {
			deleted = append(deleted, i)
			continue
		}
		sub, ok := s.patch(member.value, value)
		if !ok {
			return nil, false
		}
		edits = append(edits, sub...)
	}
	var added []string
	for key := range wanted {
		if !have[key] {
			added = append(added, key)
		}
	}
	slices.Sort(added)
	switch {
	case len(deleted) > 0 && len(added) > 0, len(n.members) == 0 && len(added) > 0:
		return s.replace(n, wanted), true
	case len(deleted) > 0:
		return append(edits, s.deleteMembers(n, deleted)...), true
	case len(added) > 0:
		return append(edits, s.addMembers(n, wanted, added)...), true
	}
	return edits, true
}

// deleteMembers cuts members out: each one with the text up to the next member,
// and a trailing run with the comma before it.
func (s jsonStyle) deleteMembers(n *jsonNode, deleted []int) []jsonEdit {
	drop := map[int]bool{}
	lastKept := -1
	for _, i := range deleted {
		drop[i] = true
	}
	for i := range n.members {
		if !drop[i] {
			lastKept = i
		}
	}
	if lastKept < 0 {
		return []jsonEdit{{start: n.start + 1, end: n.end - 1}}
	}
	var edits []jsonEdit
	for i := range n.members {
		if !drop[i] || i > lastKept {
			continue
		}
		edits = append(edits, jsonEdit{start: n.members[i].start, end: n.members[i+1].start})
	}
	if lastKept < len(n.members)-1 {
		edits = append(edits, jsonEdit{start: n.members[lastKept].value.end, end: n.members[len(n.members)-1].value.end})
	}
	return edits
}

// addMembers writes the new members. In an object whose keys are sorted (the
// way the installer writes them) a new key goes to its sorted place, so a file
// the installer wrote earlier stays in the same form; in any other object the new
// keys go to the end, and the client's own order is kept.
func (s jsonStyle) addMembers(n *jsonNode, wanted map[string]any, keys []string) []jsonEdit {
	multiline := bytes.IndexByte(s.data[n.start:n.end], '\n') >= 0
	sorted := slices.IsSortedFunc(n.members, func(a, b jsonMember) int { return strings.Compare(a.key, b.key) })
	before := map[int][]string{} // index of the member a new key goes in front of
	var atEnd []string
	for _, key := range keys {
		place := len(n.members)
		if sorted {
			place, _ = slices.BinarySearchFunc(n.members, key, func(m jsonMember, k string) int { return strings.Compare(m.key, k) })
		}
		if place == len(n.members) {
			atEnd = append(atEnd, key)
		} else {
			before[place] = append(before[place], key)
		}
	}
	var edits []jsonEdit
	for place, group := range before {
		member := n.members[place]
		indent := s.lineIndent(member.start)
		var b strings.Builder
		for _, key := range group {
			quoted := s.compact(key)
			if multiline {
				b.WriteString(quoted + ": " + s.text(wanted[key], indent) + ",\n" + indent)
			} else {
				b.WriteString(quoted + ":" + s.compact(wanted[key]) + ",")
			}
		}
		edits = append(edits, jsonEdit{start: member.start, end: member.start, text: b.String()})
	}
	if len(atEnd) > 0 {
		last := n.members[len(n.members)-1]
		indent := s.lineIndent(last.start)
		var b strings.Builder
		for _, key := range atEnd {
			quoted := s.compact(key)
			if multiline {
				b.WriteString(",\n" + indent + quoted + ": " + s.text(wanted[key], indent))
			} else {
				b.WriteString("," + quoted + ":" + s.compact(wanted[key]))
			}
		}
		edits = append(edits, jsonEdit{start: last.value.end, end: last.value.end, text: b.String()})
	}
	return edits
}

func (s jsonStyle) patchArray(n *jsonNode, wanted []any) ([]jsonEdit, bool) {
	if edits, handled := s.patchArrayByData(n, wanted); handled {
		return edits, true
	}
	switch {
	case len(wanted) >= len(n.elems):
		var edits []jsonEdit
		for i, elem := range n.elems {
			sub, ok := s.patch(elem, wanted[i])
			if !ok {
				return nil, false
			}
			edits = append(edits, sub...)
		}
		if len(wanted) == len(n.elems) {
			return edits, true
		}
		if len(n.elems) == 0 {
			return s.replace(n, wanted), true
		}
		return append(edits, s.addElements(n, wanted[len(n.elems):])...), true
	default:
		return s.deleteElements(n, wanted)
	}
}

func (s jsonStyle) addElements(n *jsonNode, more []any) []jsonEdit {
	last := n.elems[len(n.elems)-1]
	return []jsonEdit{{start: last.end, end: last.end, text: s.elementText(n, last, more)}}
}

// elementText is the text that appends the values after the element after, in
// the style of the array: ",value" for each.
func (s jsonStyle) elementText(n, after *jsonNode, more []any) string {
	multiline := bytes.IndexByte(s.data[n.start:n.end], '\n') >= 0
	indent := s.lineIndent(after.start)
	var b strings.Builder
	for _, value := range more {
		if multiline {
			b.WriteString(",\n" + indent + s.text(value, indent))
		} else {
			b.WriteString("," + s.compact(value))
		}
	}
	return b.String()
}

// patchArrayByData handles an array in which some elements are already as
// wanted. It keeps those elements as they are (text untouched), cuts the elements
// that are not wanted and appends the new ones after the last kept element. So
// an element of the user is never rewritten because a Zalki element next to it
// changed. It reports false when the wanted array is not made that way (nothing
// is equal, or a new element must come before an equal one).
func (s jsonStyle) patchArrayByData(n *jsonNode, wanted []any) ([]jsonEdit, bool) {
	olds := make([]any, len(n.elems))
	for i, elem := range n.elems {
		if decodeSettings(s.data[elem.start:elem.end], &olds[i]) != nil {
			return nil, false
		}
	}
	keep := make([]bool, len(n.elems))
	next, lastKept, firstNew := 0, -1, len(wanted)
	for w, value := range wanted {
		found := -1
		for j := next; j < len(olds) && found < 0; j++ {
			if equalJSON(olds[j], value) {
				found = j
			}
		}
		switch {
		case found < 0:
			firstNew = min(firstNew, w)
		case firstNew < w:
			return nil, false
		default:
			keep[found] = true
			next, lastKept = found+1, found
		}
	}
	if lastKept < 0 {
		return nil, false
	}
	return s.cutElements(n, keep, lastKept, s.elementText(n, n.elems[lastKept], wanted[firstNew:])), true
}

// cutElements removes the elements that are not kept, with their commas;
// lastKept is the last kept one. add is text to put right after it (in the same
// edit as the cut of the elements behind it).
func (s jsonStyle) cutElements(n *jsonNode, keep []bool, lastKept int, add string) []jsonEdit {
	var edits []jsonEdit
	for i := 0; i < lastKept; i++ {
		if !keep[i] {
			edits = append(edits, jsonEdit{start: n.elems[i].start, end: n.elems[i+1].start})
		}
	}
	end := n.elems[lastKept].end
	if lastKept < len(n.elems)-1 {
		end = n.elems[len(n.elems)-1].end
	}
	if end > n.elems[lastKept].end || add != "" {
		edits = append(edits, jsonEdit{start: n.elems[lastKept].end, end: end, text: add})
	}
	return edits
}

// deleteElements handles an array that lost elements: the wanted ones must be
// the old ones in the same order, with equal data. Anything else rewrites the array.
func (s jsonStyle) deleteElements(n *jsonNode, wanted []any) ([]jsonEdit, bool) {
	keep := make([]bool, len(n.elems))
	next := 0
	for i, elem := range n.elems {
		var old any
		if decodeSettings(s.data[elem.start:elem.end], &old) != nil {
			return nil, false
		}
		if next < len(wanted) && equalJSON(old, wanted[next]) {
			keep[i] = true
			next++
		}
	}
	if next != len(wanted) {
		return s.replace(n, wanted), true
	}
	if len(wanted) == 0 {
		return []jsonEdit{{start: n.start + 1, end: n.end - 1}}, true
	}
	lastKept := -1
	for i, kept := range keep {
		if kept {
			lastKept = i
		}
	}
	return s.cutElements(n, keep, lastKept, ""), true
}

// applyJSONEdits applies edits that do not overlap, from the end of the file.
func applyJSONEdits(data []byte, edits []jsonEdit) ([]byte, error) {
	slices.SortStableFunc(edits, func(a, b jsonEdit) int { return b.start - a.start })
	out := append([]byte(nil), data...)
	limit := len(data) + 1
	for _, edit := range edits {
		if edit.start < 0 || edit.end < edit.start || edit.end > limit {
			return nil, errors.New("edits overlap")
		}
		out = append(out[:edit.start], append([]byte(edit.text), out[edit.end:]...)...)
		limit = edit.start
	}
	return out, nil
}
