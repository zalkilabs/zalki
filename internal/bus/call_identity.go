package bus

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

// callIdentity owns call records, attestation and the live proofs of a Store.
// A view is made from the current Store so copies retain their own options and
// share only the existing live proof table, never an earlier Store snapshot.
type callIdentity struct{ store Store }

func calls(s Store) callIdentity { return callIdentity{store: s} }

func (c callIdentity) issuesProofs() bool { return c.store.grants != nil }

// ttlOf is how long a record of this source lives: the source's own time, or two minutes.
func ttlOf(source agent.CallSource) time.Duration {
	if source.RecordTTL > 0 {
		return source.RecordTTL
	}
	return callTTL
}

// ttlOfKind is the time to live of the records of one agent kind.
func ttlOfKind(registry *agent.Registry, kind string) time.Duration {
	for _, source := range registry.CallSources() {
		if source.Kind == kind {
			return ttlOf(source.CallSource)
		}
	}
	return callTTL
}

// longestTTL is the longest time to live of any declared source: a record is
// stale for trimming only after that.
func longestTTL(registry *agent.Registry) time.Duration {
	longest := callTTL
	for _, source := range registry.CallSources() {
		longest = max(longest, ttlOf(source.CallSource))
	}
	return longest
}

// record writes the hook record, including a call made inside a subagent of the
// chat: the server refuses such a call, because a subagent does not act as its parent.
func (c callIdentity) record(actor, callID string, subagent bool) error {
	s := c.store
	if !validCallID(callID) {
		return model.NewError(model.CodeInvalidInput, "call id is empty, too long or has a control character")
	}
	current, err := s.session(actor)
	if err != nil {
		return actorLookupError(actor, err)
	}
	if current.Retired {
		return model.NewError(model.CodeUnavailable, "session is retired; registration is required")
	}
	dir := filepath.Join(s.dir, callsDir)
	if err := privateDir(dir); err != nil {
		return err
	}
	trimCalls(dir, time.Now(), longestTTL(s.registry))
	record := callRecord{Actor: actor, Generation: current.Generation, ExpiresAt: time.Now().Add(ttlOfKind(s.registry, current.Kind)).UTC().Format(time.RFC3339Nano), Subagent: subagent}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(callPath(s.dir, callID), append(encoded, '\n'))
}

// proves reports whether key is the session's capability or the proof of one of
// its running calls.
func (c callIdentity) proves(session model.Session, key string) bool {
	s := c.store
	if s.grants.holds(key, session) {
		return true
	}
	hash := sha256.Sum256([]byte(key))
	return subtle.ConstantTimeCompare([]byte(session.KeyHash), []byte(hex.EncodeToString(hash[:]))) == 1
}

// attest finds the session that makes a tool call from the call's _meta.
// attested is false when the _meta has no call key that an adapter declares:
// the call then has no host identity and the capability rules apply. When it is
// true and err is nil, the grant is the proof for this call; the caller must
// Release it when the call ends.
func (c callIdentity) attest(meta map[string]any) (grant CallGrant, attested bool, err error) {
	s := c.store
	source, found, err := matchCallSource(s.registry.CallSources(), meta)
	if !found || err != nil {
		return CallGrant{}, found, err
	}
	if !c.issuesProofs() {
		return CallGrant{}, true, model.NewError(model.CodeInternal, "this store does not issue call proofs")
	}
	if source.Direct {
		return c.attestChat(source, meta)
	}
	record, err := c.takeCall(metaString(meta, source.CallKey), ttlOf(source.CallSource))
	if errors.Is(err, errNoCallRecord) && source.MissingRecordHint != "" {
		err = model.NewError(model.CodeUnauthorized, "%s. %s", noCallRecordText, source.MissingRecordHint)
	}
	if err != nil {
		return CallGrant{}, true, err
	}
	if record.Subagent {
		return CallGrant{}, true, model.NewError(model.CodeUnauthorized, "%s", subagentText)
	}
	if !strings.HasPrefix(record.Actor, source.Kind+":") {
		return CallGrant{}, true, model.NewError(model.CodeUnauthorized, "the hook record for this call belongs to another client")
	}
	if source.SessionKey != "" {
		reported, err := s.sessionID(source.Kind, metaString(meta, source.SessionKey))
		if err != nil || record.Actor != reported {
			return CallGrant{}, true, model.NewError(model.CodeUnauthorized, "the client reports another chat than the hook record")
		}
	}
	grant, err = c.issueAttestedCall(record)
	return grant, true, err
}

// subagentText is the refusal of a Zalki call made inside a subagent.
const subagentText = "Zalki tools work only in the main chat; hand the result to the main chat to send it."

const noChatText = "Zalki does not know this chat: the client's hook has not registered it"

// attestChat is attest for a client that names the chat and not the call: the
// chat must be registered, and the proof is bound to its current registration.
func (c callIdentity) attestChat(source agent.KindCallSource, meta map[string]any) (CallGrant, bool, error) {
	s := c.store
	actor, err := s.sessionID(source.Kind, metaString(meta, source.SessionKey))
	if err != nil {
		return CallGrant{}, true, model.NewError(model.CodeUnauthorized, "the client's chat id cannot be used")
	}
	current, err := s.session(actor)
	if errors.Is(err, os.ErrNotExist) {
		text := noChatText
		if source.MissingRecordHint != "" {
			text += ". " + source.MissingRecordHint
		}
		return CallGrant{}, true, model.NewError(model.CodeUnauthorized, "%s", text)
	}
	if err != nil {
		return CallGrant{}, true, err
	}
	grant, issueErr := c.issueAttestedCall(callRecord{Actor: actor, Generation: current.Generation})
	return grant, true, issueErr
}

// matchCallSource picks the adapter whose call key the _meta carries. Two
// matching keys are refused: the call would have two owners.
func matchCallSource(sources []agent.KindCallSource, meta map[string]any) (agent.KindCallSource, bool, error) {
	var matches []agent.KindCallSource
	for _, source := range sources {
		if metaString(meta, source.Key()) != "" {
			matches = append(matches, source)
		}
	}
	switch len(matches) {
	case 0:
		return agent.KindCallSource{}, false, nil
	case 1:
		return matches[0], true, nil
	}
	return agent.KindCallSource{}, true, errors.New("the call names more than one client; Zalki cannot tell which chat it is from")
}

func metaString(meta map[string]any, key string) string {
	value, _ := meta[key].(string)
	return value
}
