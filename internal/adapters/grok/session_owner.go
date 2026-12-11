package grok

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// SessionOwner reads the complete native list without treating the newest row
// as its only live chat. Multiple chats can genuinely share the same process.
func (Adapter) SessionOwner(profile, nativeID string) (*model.ProcessRef, error) {
	if profile == "" {
		profile = (Adapter{}).ConfigDir()
	}
	if !filepath.IsAbs(profile) || filepath.Clean(profile) != profile || nativeID == "" {
		return nil, statefile.ErrInvalidData
	}
	raw, err := statefile.ReadBytes(filepath.Join(profile, activeSessionsFile), maxSessionsFile)
	if err != nil {
		return nil, err
	}
	var rows []ownerRow
	if err := json.Unmarshal(raw, &rows); err != nil || rows == nil {
		return nil, statefile.ErrInvalidData
	}
	if err := validateOwnerRows(rows); err != nil {
		return nil, &ownerObservationError{err}
	}
	for _, row := range rows {
		if strings.EqualFold(row.SessionID, nativeID) {
			return listedSessionOwner(row)
		}
	}
	return nil, nil
}

type ownerRow struct {
	SessionID string          `json:"session_id"`
	PID       int             `json:"pid"`
	PIDStart  json.RawMessage `json:"pid_start"`
}

func validateOwnerRows(rows []ownerRow) error {
	seen := map[string]bool{}
	for _, row := range rows {
		id := strings.ToLower(row.SessionID)
		if id == "" || strings.ContainsAny(id, "\x00\r\n") || row.PID <= 1 || seen[id] {
			return statefile.ErrInvalidData
		}
		seen[id] = true
	}
	return nil
}

func listedSessionOwner(row ownerRow) (*model.ProcessRef, error) {
	info, err := procwatch.Read(row.PID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Zombie || info.UID != uint32(os.Getuid()) || info.Start == "" || !nativeStartMatches(row.PIDStart, info.Start) { //nolint:gosec // G115: getuid returns a Unix uid_t.
		return nil, nil
	}
	return &model.ProcessRef{PID: info.PID, Start: info.Start, Role: ownerRole}, nil
}

// Grok records microseconds on Darwin; procwatch spells the same value as
// seconds.microseconds. Other numeric representations without an exact
// comparison are unknown; the current OS fingerprint cannot verify a stale row.
func nativeStartMatches(raw json.RawMessage, observed string) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false // No native start means no exact ownership proof.
	}
	value := string(raw)
	if raw[0] == '"' {
		if err := json.Unmarshal(raw, &value); err != nil {
			return false
		}
		if value == observed {
			return true
		}
	}
	number, err := strconv.ParseUint(value, 10, 64)
	if err != nil || number == 0 {
		return false
	}
	parts := strings.Split(observed, ".")
	if len(parts) == 2 && len(parts[1]) == 6 {
		return value == parts[0]+parts[1]
	}
	return false
}

// A complete parsed list with contradictory/incomplete rows is an observation,
// unlike a file/OS read failure that supplied no native evidence.
type ownerObservationError struct{ cause error }

func (e *ownerObservationError) Error() string             { return e.cause.Error() }
func (e *ownerObservationError) Unwrap() error             { return e.cause }
func (*ownerObservationError) ObservedOwnerConflict() bool { return true }
