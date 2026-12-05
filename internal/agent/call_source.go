package agent

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// PreToolUse is the common event of a hook that runs before a tool call. Core
// answers it by recording which session makes the call; no adapter code runs.
const PreToolUse = "PreToolUse"

// ZalkiToolPrefix starts the name of every tool of the zalki MCP server: a
// client names an MCP tool mcp__<server>__<tool>. Core records a call only for
// such a tool, whatever the client's hook matcher lets through.
const ZalkiToolPrefix = "mcp__zalki__"

// CallSource says where a client puts the id the host gave to one tool call.
// A hook of the same client sees the same id before the call runs, writes it
// down for the session, and core uses it to find the calling session. The
// model never holds this id as a secret.
type CallSource struct {
	// CallKey is the key in the call's _meta that holds the call id.
	CallKey string
	// SessionKey is optional. It is the key in the call's _meta that holds the
	// native session id; core then requires the call to come from that session.
	SessionKey string
	// RecordTTL is how long the record of a call stays valid. Zero means two
	// minutes. A client whose hook runs before a prompt that the user answers
	// slowly needs more. At most 30 minutes.
	RecordTTL time.Duration
	// Direct says the call carries the id of the chat itself, in SessionKey, and
	// no id of the call: the client has no hook that runs before a call. Core
	// then finds the chat from that id alone and no record is written or read
	// (CallKey and RecordTTL stay empty). Such a call is as strong as the _meta
	// the client writes: a process of the same user that writes _meta by hand
	// can name any chat that is registered.
	Direct bool
	// MissingRecordHint is the sentence core adds to the refusal of a call that
	// has no hook record (or, for a Direct source, names a chat that is not
	// registered), for the client's most likely cause (for example a hook the
	// user has not trusted yet). It is optional: one line, at most 200 bytes.
	MissingRecordHint string
}

// Key is the _meta key that tells core a call belongs to this source: the call
// key, or for a Direct source the session key.
func (c CallSource) Key() string {
	if c.Direct {
		return c.SessionKey
	}
	return c.CallKey
}

// CallSourceAdapter is implemented by an adapter whose client names each tool
// call. An adapter without it keeps the capability argument.
type CallSourceAdapter interface {
	CallSource() CallSource
}

// KindCallSource is a call source and the agent kind that owns it.
type KindCallSource struct {
	Kind string
	CallSource
}

// CallSources lists the sources the registered adapters declare, by kind.
func (r *Registry) CallSources() []KindCallSource {
	if r == nil {
		return nil
	}
	var sources []KindCallSource
	for kind, adapter := range r.adapters {
		if declared, ok := adapter.(CallSourceAdapter); ok {
			sources = append(sources, KindCallSource{Kind: kind, CallSource: declared.CallSource()})
		}
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].Kind < sources[j].Kind })
	return sources
}

// maxCallKeyBytes bounds a declared _meta key.
const maxCallKeyBytes = 128

// maxCallHintBytes bounds a declared hint.
const maxCallHintBytes = 200

// maxRecordTTL bounds a declared record time.
const maxRecordTTL = 30 * time.Minute

// validateCallSource checks one declared source.
func validateCallSource(adapter Adapter, d AdapterDescriptor) error {
	kind := d.Kind
	declared, ok := adapter.(CallSourceAdapter)
	if !ok {
		if _, maps := d.Hooks[PreToolUse]; maps {
			return fmt.Errorf("%s maps PreToolUse but declares no call source", kind)
		}
		return nil
	}
	source := declared.CallSource()
	if source.Direct {
		return validateDirectSource(kind, source)
	}
	if err := validateMetaKey(source.CallKey); err != nil {
		return fmt.Errorf("%s call source key: %w", kind, err)
	}
	if source.RecordTTL < 0 || source.RecordTTL > maxRecordTTL {
		return fmt.Errorf("%s call source record time is not between 0 and %s", kind, maxRecordTTL)
	}
	if len(source.MissingRecordHint) > maxCallHintBytes || strings.ContainsFunc(source.MissingRecordHint, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return fmt.Errorf("%s call source hint is longer than %d bytes or has a control character", kind, maxCallHintBytes)
	}
	if source.SessionKey == "" {
		return nil
	}
	if err := validateMetaKey(source.SessionKey); err != nil {
		return fmt.Errorf("%s call source session key: %w", kind, err)
	}
	if source.SessionKey == source.CallKey {
		return fmt.Errorf("%s call source uses one key for the call and the session", kind)
	}
	return nil
}

// validateDirectSource checks a source that names the chat and not the call.
func validateDirectSource(kind string, source CallSource) error {
	if source.CallKey != "" || source.RecordTTL != 0 {
		return fmt.Errorf("%s declares a direct call source with a call key or a record time", kind)
	}
	if err := validateMetaKey(source.SessionKey); err != nil {
		return fmt.Errorf("%s call source session key: %w", kind, err)
	}
	if len(source.MissingRecordHint) > maxCallHintBytes || strings.ContainsFunc(source.MissingRecordHint, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return fmt.Errorf("%s call source hint is longer than %d bytes or has a control character", kind, maxCallHintBytes)
	}
	return nil
}

func validateMetaKey(key string) error {
	switch {
	case key == "":
		return errors.New("is empty")
	case len(key) > maxCallKeyBytes:
		return fmt.Errorf("is longer than %d bytes", maxCallKeyBytes)
	case key == "progressToken":
		return errors.New("is the protocol's progress key")
	case strings.ContainsFunc(key, func(r rune) bool { return r < ' ' || r > '~' }):
		return errors.New("has a character that is not printable ASCII")
	}
	return nil
}

// validateCallSources refuses two kinds that read the same call key: a call
// would then belong to either one.
func validateCallSources(sources []KindCallSource) error {
	seen := map[string]string{}
	for _, source := range sources {
		if other, dup := seen[source.Key()]; dup {
			return fmt.Errorf("%s and %s declare the same call key", other, source.Kind)
		}
		seen[source.Key()] = source.Kind
	}
	return nil
}
