package agent

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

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

// validateCallSource checks one declared source.
func validateCallSource(adapter Adapter, kind string) error {
	declared, ok := adapter.(CallSourceAdapter)
	if !ok {
		return nil
	}
	source := declared.CallSource()
	if err := validateMetaKey(source.CallKey); err != nil {
		return fmt.Errorf("%s call source key: %w", kind, err)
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
		if other, dup := seen[source.CallKey]; dup {
			return fmt.Errorf("%s and %s declare the same call key", other, source.Kind)
		}
		seen[source.CallKey] = source.Kind
	}
	return nil
}
