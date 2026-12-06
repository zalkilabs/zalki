package bus

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// A client's own hook sees the id of a tool call before the call runs. It
// writes a short-lived record for that id; the MCP server reads the record once
// when the call arrives. So the calling session is known without a secret that
// the model has to copy.
const (
	callsDir = "calls"
	callTTL  = 2 * time.Minute
	// callClockSlack is how much older than callTTL a record file may be before it is
	// refused or trimmed. The file time comes from the kernel, and on some systems (Linux)
	// that is a coarse clock that can be some milliseconds behind time.Now(), which the
	// writer used for expires_at. The slack is a few seconds, so a brand-new record is never
	// refused for that, and it stretches no record's life by more than this.
	callClockSlack = 5 * time.Second
	maxCallFiles   = 64
	// maxCallIDBytes bounds a host's call id.
	maxCallIDBytes = 256
	callRecordSize = 4 * 1024
)

// CallProofPrefix starts every call proof. A proof is accepted only from the
// call it was made for, so a value with this prefix is never a valid
// capability argument.
const CallProofPrefix = "call-"

// callRecord is what a hook leaves for one call. It has no schema field.
type callRecord struct {
	Actor      string `json:"actor"`
	Generation string `json:"generation"`
	ExpiresAt  string `json:"expires_at"`
	// Subagent marks a call made inside a subagent of the chat. The record
	// lives for one call, so this field needs no migration.
	Subagent bool `json:"subagent,omitempty"`
}

func callPath(dir, callID string) string {
	sum := sha256.Sum256([]byte(callID))
	return filepath.Join(dir, callsDir, hex.EncodeToString(sum[:16])+".json")
}

func validCallID(id string) bool {
	return id != "" && len(id) <= maxCallIDBytes && !strings.ContainsFunc(id, func(r rune) bool { return r < ' ' || r == 0x7f })
}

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

// RecordCall is for the client's hook. It stores that the call callID is made
// by the live session actor, for one read and for the time to live of its client
// (two minutes unless the client's call source says otherwise).
func (s Store) RecordCall(actor, callID string) error { return recordCall(s, actor, callID, false) }

// recordCall is RecordCall with the mark of a call made inside a subagent of the
// chat: the server refuses such a call, because a subagent does not act as its parent.
func recordCall(s Store, actor, callID string, subagent bool) error {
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

// trimCalls removes expired records and keeps room for one more under the cap.
// The oldest records go first. Errors are ignored: a record that stays is read
// and refused when it is old.
func trimCalls(dir string, now time.Time, ttl time.Duration) {
	trimRecords(dir, now, ttl, maxCallFiles)
}

// trimRecords is trimCalls for any record folder: records older than ttl go,
// then the oldest go until fewer than limit remain.
func trimRecords(dir string, now time.Time, ttl time.Duration, limit int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type aged struct {
		path string
		mod  time.Time
	}
	var kept []aged
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		stale := now.Sub(info.ModTime()) > ttl+callClockSlack
		if stale {
			_ = os.Remove(path)
			continue
		}
		// A temporary file of a write and a record that is being read are not
		// records: they are never counted and never removed while they are fresh.
		if strings.HasSuffix(entry.Name(), ".json") {
			kept = append(kept, aged{path, info.ModTime()})
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].mod.Before(kept[j].mod) })
	for len(kept) >= limit {
		_ = os.Remove(kept[0].path)
		kept = kept[1:]
	}
}

const noCallRecordText = "Zalki cannot tell which chat this call is from: the client hook left no record for it"

var errNoCallRecord = model.NewError(model.CodeUnauthorized, "%s", noCallRecordText)

// Why takeRecord found no usable record. The caller words its own message.
var (
	errRecordMissing = errors.New("no record")
	errRecordExpired = errors.New("record expired")
)

// takeCall reads the record of a call and removes it in the same step, so a
// second call with the same id finds nothing.
func (s Store) takeCall(callID string, ttl time.Duration) (callRecord, error) {
	if !validCallID(callID) {
		return callRecord{}, errNoCallRecord
	}
	record, err := takeRecord(callPath(s.dir, callID), ttl, func(r callRecord) string { return r.ExpiresAt })
	switch {
	case errors.Is(err, errRecordExpired):
		return callRecord{}, model.NewError(model.CodeUnauthorized, "the hook record for this call has expired; call the tool again")
	case err != nil:
		return callRecord{}, errNoCallRecord
	}
	return record, nil
}

// takeRecord moves the record at path away and reads it, so one reader gets it.
// expiresAt names the record's own expiry. The file's own age caps the
// lifetime: a record never lives longer than ttl after it was written, whatever
// its expiry says.
func takeRecord[T any](path string, ttl time.Duration, expiresAt func(T) string) (T, error) {
	var record, none T
	taken := path + ".taken-" + newID()
	if err := os.Rename(path, taken); err != nil {
		return none, errRecordMissing
	}
	defer os.Remove(taken) //nolint:errcheck // The record is spent either way.
	info, err := os.Stat(taken)
	if err != nil {
		return none, errRecordMissing
	}
	raw, err := statefile.ReadBytes(taken, callRecordSize)
	if err != nil || statefile.DecodeStrictRecordJSON(raw, &record) != nil {
		return none, errRecordMissing
	}
	expires, err := time.Parse(time.RFC3339Nano, expiresAt(record))
	if err != nil {
		return none, errRecordMissing
	}
	if callRecordExpired(expires, info.ModTime(), time.Now(), ttl) {
		return none, errRecordExpired
	}
	return record, nil
}

// callRecordExpired says whether a record is too old to be used. ttl is the lifetime of the
// kind of record (callTTL for a call). Three limits, none of which compares the file time with
// the clock of the writer:
//   - expires_at must not be more than ttl ahead of now: a real record was written at most ttl
//     ago and expires ttl after it was written, so a record that claims more is not one a hook
//     wrote;
//   - the file must not be older than ttl plus callClockSlack, whatever expires_at says, so no
//     record lives longer than that after it was written;
//   - expires_at must be later than now.
func callRecordExpired(expires, modTime, now time.Time, ttl time.Duration) bool {
	return expires.After(now.Add(ttl)) || now.Sub(modTime) > ttl+callClockSlack || !now.Before(expires)
}

// CallGrant is the proof of one tool call. It lives in memory of this process
// and works only until Release is called.
type CallGrant struct {
	Actor   string
	Proof   string
	Release func()
}

// callGrants holds the proofs of calls that are running now.
type callGrants struct {
	mu     sync.Mutex
	active map[string]callRecord
}

func newCallGrants() *callGrants { return &callGrants{active: map[string]callRecord{}} }

func (g *callGrants) add(record callRecord) (string, func()) {
	proof := CallProofPrefix + newID() + newID()
	g.mu.Lock()
	g.active[proof] = record
	g.mu.Unlock()
	return proof, func() {
		g.mu.Lock()
		delete(g.active, proof)
		g.mu.Unlock()
	}
}

// holds reports whether proof is a running call of exactly this session.
func (g *callGrants) holds(proof string, session model.Session) bool {
	if g == nil || !strings.HasPrefix(proof, CallProofPrefix) {
		return false
	}
	g.mu.Lock()
	record, ok := g.active[proof]
	g.mu.Unlock()
	return ok && record.Actor == session.ID && record.Generation == session.Generation
}

// proves reports whether key is the session's capability or the proof of one of
// its running calls.
func (s Store) proves(session model.Session, key string) bool {
	if s.grants.holds(key, session) {
		return true
	}
	hash := sha256.Sum256([]byte(key))
	return subtle.ConstantTimeCompare([]byte(session.KeyHash), []byte(hex.EncodeToString(hash[:]))) == 1
}

// AttestCall finds the session that makes a tool call from the call's _meta.
// attested is false when the _meta has no call key that an adapter declares:
// the call then has no host identity and the capability rules apply. When it is
// true and err is nil, the grant is the proof for this call; the caller must
// Release it when the call ends.
func (s Store) AttestCall(meta map[string]any) (grant CallGrant, attested bool, err error) {
	source, found, err := matchCallSource(s.registry.CallSources(), meta)
	if !found || err != nil {
		return CallGrant{}, found, err
	}
	if s.grants == nil {
		return CallGrant{}, true, model.NewError(model.CodeInternal, "this store does not issue call proofs")
	}
	if source.Direct {
		return s.attestChat(source, meta)
	}
	record, err := s.takeCall(metaString(meta, source.CallKey), ttlOf(source.CallSource))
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
	current, err := s.session(record.Actor)
	if err != nil {
		return CallGrant{}, true, actorLookupError(record.Actor, err)
	}
	if current.Generation != record.Generation {
		return CallGrant{}, true, model.NewError(model.CodeUnauthorized, "the hook record is from an older registration of this session; call the tool again")
	}
	proof, release := s.grants.add(record)
	return CallGrant{Actor: record.Actor, Proof: proof, Release: release}, true, nil
}

// subagentText is the refusal of a Zalki call made inside a subagent.
const subagentText = "Zalki tools work only in the main chat; hand the result to the main chat to send it."

const noChatText = "Zalki does not know this chat: the client's hook has not registered it"

// attestChat is AttestCall for a client that names the chat and not the call: the
// chat must be registered, and the proof is bound to its current registration.
func (s Store) attestChat(source agent.KindCallSource, meta map[string]any) (CallGrant, bool, error) {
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
	proof, release := s.grants.add(callRecord{Actor: actor, Generation: current.Generation})
	return CallGrant{Actor: actor, Proof: proof, Release: release}, true, nil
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
