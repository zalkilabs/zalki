package bus

import (
	"path/filepath"
	"strings"

	"github.com/zalkilabs/zalki/internal/model"
)

// Membership authority requires an error-reporting complete enumeration. The
// same private-directory reader is used by prune; Glob is not completeness proof.
func readAdmissionCoreRows(s Store) ([]model.Session, error) {
	dir := filepath.Join(s.dir, "sessions")
	entries, err := readPruneDirectory(dir)
	if err != nil {
		return nil, err
	}
	rows := []model.Session{}
	for _, entry := range entries {
		stem, jsonFile := strings.CutSuffix(entry.Name(), ".json")
		if !jsonFile {
			continue
		}
		id, valid := watchNameID(stem)
		if !valid {
			return nil, admissionFailure("unclassified_membership", nil)
		}
		kind, _, _ := strings.Cut(id, ":")
		if kind != "grok" {
			if _, err := s.registry.Lookup(kind); err != nil {
				return nil, admissionFailure("unclassified_membership", err)
			}
			continue // A recognized non-Grok filename cannot be a Grok registration.
		}
		path := filepath.Join(dir, entry.Name())
		row, err := s.readSession(path)
		if err != nil {
			return nil, err
		}
		expected, err := s.sessionRecordPath(row.ID)
		if err != nil || expected != path || row.ID != id || row.Kind != "grok" {
			return nil, admissionFailure("unclassified_membership", err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}
