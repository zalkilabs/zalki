package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

const recordSchema = 1

// Versioned journal reads require a current schema header.
func readRecord(path string, value any, schema *int) error {
	if err := readJSON(path, value); err != nil {
		return err
	}
	if *schema != recordSchema {
		return model.NewError(model.CodeUnsupportedSchema, "unsupported journal schema %d", *schema)
	}
	return nil
}

func (s Store) readSession(path string) (model.Session, error) {
	raw, err := readScopedPluginBytes(s, path, maxStateFileBytes)
	if err != nil {
		return model.Session{}, err
	}
	return decodeStoredSession(s, raw)
}

func decodeStoredSession(s Store, raw []byte) (model.Session, error) {
	var v model.Session
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, err
	}
	if v.Schema != recordSchema {
		return v, model.NewError(model.CodeUnsupportedSchema, "unsupported session schema %d", v.Schema)
	}
	if expected, err := s.sessionID(v.Kind, v.NativeID); err != nil || expected != v.ID {
		return v, model.NewError(model.CodeInvalidIdentity, "native and Zalki session identities do not match")
	}
	if err := validateStoredSession(s, v); err != nil {
		return v, err
	}
	var err error
	v.AdapterState, err = s.decodeAdapterState(v.Kind, agent.StateInput{State: v.AdapterState})
	return v, err
}

func canonicalNativeID(id string) (string, error) {
	if len(id) == 0 || len(id) > 1024 || !utf8.ValidString(id) || strings.ContainsFunc(id, unicode.IsControl) {
		return "", model.NewError(model.CodeInvalidIdentity, "native session ID must be 1..1024 UTF-8 bytes without control characters")
	}
	if uuid, err := model.UUID(id); err == nil {
		return uuid, nil
	}
	return id, nil
}

// Length-prefixed components prevent ambiguity even when native IDs contain
// separators. UUID-shaped native IDs keep their original public address.
func derivedID(namespace string, parts ...string) string {
	return model.DeriveUUID(namespace, parts...)
}

// sessionIssue describes one skipped file. ID comes from its filename, never
// from an unvalidated record, and is only diagnostic metadata.
type sessionIssue struct {
	ID     string
	Reason string
}

// scanSessions is shared by list, prune, diagnostics and exit observation.
// Caller holds the journal lock; directory scan errors remain fatal.
func (s Store) scanSessions() ([]model.Session, []sessionIssue, error) {
	files, err := sessionFiles(filepath.Join(s.dir, "sessions"))
	if err != nil {
		return nil, nil, err
	}
	items, issues := []model.Session{}, []sessionIssue{}
	for _, path := range files {
		id, validName := watchNameID(strings.TrimSuffix(filepath.Base(path), ".json"))
		if !validName {
			issues = append(issues, sessionIssue{filepath.Base(path), "session_identity_mismatch"})
			continue
		}
		v, readErr := s.readSession(path)
		if readErr == nil {
			expected, pathErr := s.sessionPath(v.ID)
			if pathErr != nil || expected != path || v.ID != id || !strings.HasPrefix(v.ID, v.Kind+":") {
				readErr = model.NewError(model.CodeInvalidIdentity, "session file identity mismatch")
			}
		}
		if readErr != nil {
			reason := sessionIssueReason(readErr)
			kind, _, _ := strings.Cut(id, ":")
			if _, err := s.registry.Lookup(kind); err != nil {
				reason = "session_adapter_missing"
			}
			issues = append(issues, sessionIssue{id, reason})
			continue
		}
		items = append(items, v)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items, issues, nil
}

// sessionFiles lists the *.json entries of the sessions folder in name order. A
// missing folder is an empty list; a folder that cannot be read is an error,
// so it is never taken for a list with no sessions.
func sessionFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			files = append(files, filepath.Join(dir, entry.Name()))
		}
	}
	return files, nil
}

func (s Store) rawSessions() ([]model.Session, error) {
	sessions, _, err := s.scanSessions()
	return sessions, err
}

// A session whose shape is not valid is refused before authority or liveness is
// used: a process owner on a client that has none, a missing plugin policy, or
// a missing absolute config root. Present damaged policy remains closed by its
// existing parser and explicit-off repair.
func validateStoredSession(s Store, v model.Session) error {
	if !s.tracksOwnProcess(v.Kind) && v.Owner != nil {
		return errSessionUnsupported
	}
	policy := bytes.TrimSpace(v.PluginPolicy)
	if len(policy) == 0 || bytes.Equal(policy, []byte("null")) {
		return errSessionUnsupported
	}
	return validateStoredConfigRoot(s, v)
}
