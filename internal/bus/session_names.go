package bus

import (
	"os"
	"strings"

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
}

// resolve runs under the journal lock so ambiguity detection and reservation
// share a registry snapshot. Only registered sessions can be addressed by name.
func (s Store) resolve(destination string) (model.Session, error) {
	if _, err := s.sessionRecordPath(destination); err == nil {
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
	var matches []model.Session
	var ids []string
	for _, session := range sessions {
		if session.Name == name && (kind == "" || session.Kind == kind) {
			matches, ids = append(matches, session), append(ids, session.ID)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return model.Session{}, model.NewError(model.CodeConflict, "ambiguous session name %q; use an exact ID: %s", destination, strings.Join(ids, ", "))
	}
	if _, err := model.UUID(destination); err == nil {
		return model.Session{}, model.NewError(model.CodeUnavailable, "no registered session named %q; to needs a complete kind:UUID from list_agents or a session name, and a message ID is not an address: to answer a message use reply_message with its message_id", destination)
	}
	if starts := sessionsStartingWith(s, destination); len(starts) > 0 {
		return model.Session{}, model.NewError(model.CodeUnavailable, "no registered session named %q; %s", destination, startOfIDHint(starts))
	}
	return model.Session{}, model.NewError(model.CodeUnavailable, "no registered session named %q; use list_agents for names and exact IDs", destination)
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
