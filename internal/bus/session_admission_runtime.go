package bus

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// This version covers admission, recovery and coverage-floor meaning. Raising
// it requires invalidating or migrating any old floor whose meaning changes.
const admissionRules = "grok-admission/1"

func admissionBuild() string { return admissionRules }

type admissionSnapshot struct {
	files   admissionFiles
	rows    []model.Session
	records []admissionRecord
	meta    eventMetadata
	head    admissionCursor
}

func admissionHead(dir string) (eventMetadata, admissionCursor, error) {
	meta, _, err := (commitWriter{dir: dir}).readMetadata()
	if err != nil || meta.Count == 0 {
		return meta, admissionCursor{}, err
	}
	r, err := admissionEventAt(dir, meta, meta.Last)
	return meta, admissionCursor{meta.Epoch, meta.Last, r.Event.ID}, err
}

func admissionEventAt(dir string, meta eventMetadata, sequence uint64) (eventRecord, error) {
	raw, err := statefile.ReadBytes(filepath.Join(dir, eventRecordPath(sequence)), maxEventBytes)
	if err != nil {
		return eventRecord{}, err
	}
	var record eventRecord
	if err := decodeEventJSON(raw, &record); err != nil {
		return record, err
	}
	if err := record.validate(); err != nil {
		return record, err
	}
	if record.Epoch != meta.Epoch || record.Sequence != sequence {
		return record, statefile.ErrInvalidData
	}
	return record, nil
}

func (s Store) observeAdmissionOwner(current model.Session) (*model.ProcessRef, error) {
	a, err := s.registry.Lookup(current.Kind)
	if err != nil {
		return nil, err
	}
	if source, ok := a.(agent.SessionOwnerAdapter); ok {
		owner, err := source.SessionOwner(current.NativeConfigDir, current.NativeID)
		if err != nil {
			return nil, err
		}
		return s.acceptedOwner(current.Kind, owner), nil
	}
	return s.acceptedOwner(current.Kind, current.Owner), nil
}

func readAdmissionSnapshot(s Store) (admissionSnapshot, error) {
	v := admissionSnapshot{files: admissionFilesFor(s)}
	rows, err := readAdmissionCoreRows(s)
	if err != nil {
		return v, admissionFailure("evidence_unavailable", err)
	}
	for _, row := range rows {
		if row.Kind == "grok" {
			v.rows = append(v.rows, row)
		}
	}
	if err := prepareAdmissionDirectories(v.files); err != nil {
		return v, err
	}
	v.records, err = v.files.records()
	if err != nil {
		return v, err
	}
	v.meta, v.head, err = admissionHead(s.dir)
	return v, err
}

// Initialization creates only held records. Never replace corrupt evidence or
// ordinary-write an existing exemption while adopting new sidecar state.
func initializeAdmissionRows(v admissionSnapshot) error {
	hasAvailable := false
	for _, r := range v.records {
		hasAvailable = hasAvailable || r.Available
	}
	for _, row := range v.rows {
		_, err := v.files.read(admissionSubjectOf(row))
		if errors.Is(err, os.ErrNotExist) {
			owner := row.Owner
			if hasAvailable {
				owner = nil // Preserve the unknown-arrival observation until protection.
			}
			if err := v.files.write(newHeldAdmission(admissionSubjectOf(row), owner, admissionBuild())); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

// Existing evidence already ordered its private index before publication. Read
// it without repeating mkdir barriers; only a first-use namespace may bootstrap.
func prepareAdmissionDirectories(files admissionFiles) error {
	if _, err := files.directory(false); err == nil {
		_, err = files.pendingDirectory(false)
		return err
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := files.pendingDirectory(true); err != nil {
		return err
	}
	_, err := files.directory(true)
	return err
}
