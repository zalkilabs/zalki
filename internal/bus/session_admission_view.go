package bus

import (
	"slices"

	"github.com/zalkilabs/zalki/internal/model"
)

// This is an advisory snapshot of durable holds, not a positive availability
// guarantee. New admission performs complete topology/coverage reconciliation.
// Receipt formatting does point lookups for visible Grok rows; it never scans
// retained admission history, recovers an operation or records activity.
func admissionUnavailableView(s Store, rows []model.Session) map[string]bool {
	held := map[string]bool{}
	for _, row := range rows {
		if row.Kind == "grok" && !row.Retired {
			held[row.ID] = true
		}
	}
	if len(held) == 0 {
		return held
	}
	files := admissionFilesFor(s)
	pending, err := files.pending()
	if err != nil {
		return held
	}
	meta, _, err := admissionHead(s.dir)
	if err != nil {
		return held
	}
	if !admissionViewCovered(files, meta) {
		return held
	}
	for _, row := range rows {
		if row.Kind != "grok" || row.Retired {
			continue
		}
		current, err := s.session(row.ID)
		if err != nil {
			continue
		}
		r, err := files.read(admissionSubjectOf(current))
		if err != nil || !admissionViewAvailable(r, current) {
			continue
		}
		if admissionViewScopeClear(files, pending, r.Subject) {
			held[row.ID] = false
		}
	}
	return held
}

func admissionViewScopeClear(files admissionFiles, pending []admissionPending, subject admissionSubject) bool {
	for _, p := range pending {
		r, err := files.read(p.Subject)
		if err != nil || !p.matches(r) {
			return false
		}
		if !admissionOperationActive(r.Operation) {
			continue
		}
		if r.Subject == subject || r.Operation.ScopeAll || slices.Contains(r.Operation.Peers, subject) {
			return false
		}
	}
	return true
}

func admissionViewAvailable(r admissionRecord, current model.Session) bool {
	return !current.Retired && r.Available && r.Build == admissionBuild() && !r.Missing && sameAdmissionOwner(r.Owner, current.Owner) && validAdmissionDigest(current.KeyHash)
}

func admissionViewCovered(files admissionFiles, meta eventMetadata) bool {
	floor, err := files.readCoverage()
	return err == nil && floor.coversRemovedPrefix(meta)
}
