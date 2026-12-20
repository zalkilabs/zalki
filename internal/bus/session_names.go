package bus

import (
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func (s Store) nativeNames(sessions []model.Session) {
	indexes := map[string]map[string]string{}
	for i := range sessions {
		v := &sessions[i]
		adapter, err := s.registry.Lookup(v.Kind)
		if err != nil {
			continue
		}
		names, ok := adapter.(agent.NameAdapter)
		if !ok {
			continue
		}
		name, source := names.LookupName(*v, indexes)
		if model.ValidName(name) {
			v.Name, v.NameSource = name, source
		}
	}
	withOwnerNames(s, sessions)
}

// resolve runs under the journal lock so ambiguity detection and reservation
// share a registry snapshot. Only registered sessions can be addressed by name.
func (s Store) resolve(destination string) (model.Session, error) {
	if _, err := s.sessionRecordPath(destination); err == nil {
		if err := replaceFence(s, destination); err != nil {
			return model.Session{}, err
		}
		return s.session(destination) // Exact IDs always win over names.
	}
	kind, name := "", destination
	if prefix, rest, ok := strings.Cut(destination, ":"); ok {
		if _, err := s.registry.Lookup(prefix); err == nil {
			kind, name = prefix, rest
		}
	}
	if !model.ValidName(name) {
		return model.Session{}, model.NewError(model.CodeInvalidInput, "destination must be a complete kind:UUID or an exact native session name")
	}
	sessions, err := s.sessions()
	if err != nil {
		return model.Session{}, err
	}
	matches := nameHolders(s, sessions, name, kind)
	if len(matches) == 1 {
		return resolvedSession(s, matches[0])
	}
	if len(matches) > 1 {
		return model.Session{}, newAmbiguousName(destination, matches, time.Now())
	}
	if _, err := model.UUID(destination); err == nil {
		return model.Session{}, model.NewError(model.CodeUnavailable, "no registered session named %q; to needs a complete kind:UUID from list_agents or a session name, and a message ID is not an address: to answer a message use reply_message with its message_id", destination)
	}
	if starts := sessionsStartingWith(s, destination); len(starts) > 0 {
		return model.Session{}, model.NewError(model.CodeUnavailable, "no registered session named %q; %s", destination, startOfIDHint(starts))
	}
	if ended := endedSessions(s, name, kind); len(ended) > 0 {
		return model.Session{}, model.NewError(model.CodeUnavailable, "no registered session named %q; it has ended (%s) and takes no messages; use list_agents for live sessions", destination, endedList(ended))
	}
	return model.Session{}, model.NewError(model.CodeUnavailable, "no registered session named %q; use list_agents for names and exact IDs", destination)
}

// Discovery copies redact Grok native identity and credentials. Reload the
// exact match under the resolution lock before reservation checks admission.
// A name that reaches a replaced chat is refused here, as its exact address is.
func resolvedSession(s Store, target model.Session) (model.Session, error) {
	if err := replaceFence(s, target.ID); err != nil {
		return model.Session{}, err // A replaced chat that is still listed gets no new message by its name.
	}
	if target.Kind == "grok" {
		return s.session(target.ID)
	}
	return target, nil
}

// endedSessions returns the retired sessions that had this name, and the kind
// when the address gave one. It only chooses the text of a refusal; it never
// resolves.
func endedSessions(s Store, name, kind string) []model.Session {
	all, _, err := s.scanSessions()
	if err != nil {
		return nil
	}
	var ended []model.Session
	for _, session := range all {
		if session.Retired && session.Name == name && (kind == "" || session.Kind == kind) {
			ended = append(ended, session)
		}
	}
	return ended
}

// endedList names the retired sessions by ID, at most maxAmbiguousListed of them.
func endedList(ended []model.Session) string {
	listed := ended[:min(len(ended), maxAmbiguousListed)]
	ids := make([]string, 0, len(listed)+1)
	for _, session := range listed {
		ids = append(ids, session.ID)
	}
	if left := len(ended) - len(listed); left > 0 {
		ids = append(ids, fmt.Sprintf("and %d more", left))
	}
	if len(ended) == 1 {
		return "retired session " + ids[0]
	}
	return "retired sessions " + strings.Join(ids, ", ")
}

// sessionsStartingWith returns the sessions, retired ones too, whose ID starts
// with text, when text has the form kind:hex. A plain name matches none. It only
// chooses the hint; it never resolves.
func sessionsStartingWith(s Store, text string) []model.Session {
	all, _, err := s.scanSessions()
	if err != nil {
		return nil
	}
	return idsStartingWith(text, all)
}

func idsStartingWith(text string, sessions []model.Session) []model.Session {
	text = strings.ToLower(text)
	_, digits, ok := strings.Cut(text, ":")
	if !ok || len(digits) < 4 || strings.Trim(digits, "0123456789abcdef-") != "" {
		return nil
	}
	var found []model.Session
	for _, session := range sessions {
		if len(text) < len(session.ID) && strings.HasPrefix(session.ID, text) {
			found = append(found, session)
		}
	}
	return found
}

// startOfIDHint explains an address that is the start of an ID. One match
// shows its complete ID, and says so when that session has retired.
func startOfIDHint(starts []model.Session) string {
	if len(starts) != 1 {
		return "it looks like the start of an ID, so use the complete kind:UUID from list_agents"
	}
	if starts[0].Retired {
		return "it is the start of the ID of a retired session (" + starts[0].ID + "), which takes no messages; use list_agents for live sessions"
	}
	return "it is the start of the ID " + starts[0].ID + "; use the complete kind:UUID"
}

func (s Store) hookName(id, name string, fences ...sessionFence) error {
	if name != "" && !model.ValidName(name) {
		return nil
	}
	return s.locked(func() error {
		v, err := sessionUnderFence(s, id, fences...)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		v.Name, v.NameSource = name, v.Kind+"_session_title_hook"
		if name == "" {
			v.NameSource = ""
		}
		return s.saveSession(v)
	})
}

// maxAmbiguousListed is the most matching sessions the refusal lists.
const maxAmbiguousListed = 8

// ambiguousNameError is the refusal of a name that matches more than one session. It
// is the same coded conflict as before, and it also keeps, privately, the
// sessions that its text lists (ID, folder, time and generation only) and how many
// matched, so that the clients of the listed chats can be asked about them. The kept
// sessions are not part of any text or JSON.
type ambiguousNameError struct {
	err         error
	destination string
	listed      []model.Session
	matched     int
}

func newAmbiguousName(destination string, matches []model.Session, now time.Time) *ambiguousNameError {
	listed := make([]model.Session, 0, min(len(matches), maxAmbiguousListed))
	for _, v := range matches[:min(len(matches), maxAmbiguousListed)] {
		listed = append(listed, model.Session{ID: v.ID, CWD: v.CWD, UpdatedAt: v.UpdatedAt, Generation: v.Generation})
	}
	e := &ambiguousNameError{destination: destination, listed: listed, matched: len(matches)}
	e.err = e.refusal(now, nil)
	return e
}

// refusal is the coded conflict. archived names the listed sessions that their
// client proves were archived; they are marked in the text.
func (e *ambiguousNameError) refusal(now time.Time, archived map[string]bool) error {
	return model.NewError(model.CodeConflict, "ambiguous session name %q; use an exact ID: %s", e.destination, listText(e.listed, e.matched, now, archived))
}

func (e *ambiguousNameError) Error() string { return e.err.Error() }
func (e *ambiguousNameError) Unwrap() error { return e.err }

// listText describes each listed session that has the ambiguous name: its ID, its
// folder and how long ago it was active, so the sender can choose one. A longer
// list than the cap ends with the number that was left out. A session that its
// client proves was archived is marked.
func listText(listed []model.Session, matched int, now time.Time, archived map[string]bool) string {
	parts := make([]string, 0, len(listed)+1)
	for _, session := range listed {
		mark := ""
		if archived[session.ID] {
			mark = ", archived"
		}
		parts = append(parts, session.ID+" ("+folderText(session.CWD)+", "+activeText(session.UpdatedAt, now)+mark+")")
	}
	if left := matched - len(listed); left > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", left))
	}
	return strings.Join(parts, "; ")
}

// folderText is the folder of a session as one short plain line.
func folderText(cwd string) string {
	if cwd == "" {
		return "folder unknown"
	}
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, cwd)
	if runes := []rune(text); len(runes) > 100 {
		text = "…" + string(runes[len(runes)-99:])
	}
	return "folder " + text
}

// activeText says how long ago a session was last active.
func activeText(updatedAt string, now time.Time) string {
	updated, err := time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return "last activity unknown"
	}
	age := max(now.Sub(updated), 0)
	switch {
	case age < time.Minute:
		return "active now"
	case age < time.Hour:
		return fmt.Sprintf("active %d min ago", int(age/time.Minute))
	case age < 48*time.Hour:
		return fmt.Sprintf("active %d h ago", int(age/time.Hour))
	}
	return fmt.Sprintf("active %d days ago", int(age/(24*time.Hour)))
}
