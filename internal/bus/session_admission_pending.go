package bus

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

const admissionPendingLimit = 8192

// A durable pointer is a recovery obligation, never an availability grant.
// The preimage distinguishes a crash before replacing prior terminal U by T.
type admissionPending struct {
	Schema            int              `json:"schema"`
	Subject           admissionSubject `json:"subject"`
	Token             string           `json:"token"`
	Kind              string           `json:"kind"`
	Absent            bool             `json:"absent,omitempty"`
	PreviousBarrier   string           `json:"previous_barrier,omitempty"`
	PreviousOperation string           `json:"previous_operation,omitempty"`
}

func (p admissionPending) validate() error {
	if p.Schema != admissionSchema || !p.Subject.valid() || !model.IsCanonicalUUID(p.Token) {
		return statefile.ErrInvalidData
	}
	if p.Kind != "arrival" && p.Kind != "owner-attachment" && p.Kind != "uncertainty" {
		return statefile.ErrInvalidData
	}
	if p.Absent {
		if p.PreviousBarrier != "" || p.PreviousOperation != "" {
			return statefile.ErrInvalidData
		}
	} else if !model.IsCanonicalUUID(p.PreviousBarrier) || (p.PreviousOperation != "" && !model.IsCanonicalUUID(p.PreviousOperation)) {
		return statefile.ErrInvalidData
	}
	return nil
}
func (p admissionPending) recoveryFingerprint() string {
	b, _ := json.Marshal(p)
	return admissionDigest(append([]byte("orphan-recovery/v1:"), b...))
}
func (p admissionPending) matches(r admissionRecord) bool {
	if r.Subject != p.Subject || r.Operation == nil || r.Operation.Token != p.Token {
		return false
	}
	return r.Operation.Kind == p.Kind || (r.Operation.Kind == "uncertainty" && r.Operation.Proposal == p.recoveryFingerprint())
}
func (p admissionPending) matchesPreimage(r admissionRecord) bool {
	if p.Absent || p.Subject != r.Subject || p.PreviousBarrier != r.Barrier || admissionOperationActive(r.Operation) {
		return false
	}
	if r.Operation == nil {
		return p.PreviousOperation == ""
	}
	return p.PreviousOperation == r.Operation.Token
}

func (f admissionFiles) syncDirectory(dir string) error {
	if f.syncDir != nil {
		return f.syncDir(dir)
	}
	return fsutil.SyncDir(dir)
}
func (f admissionFiles) unlink(path string) error {
	if f.remove != nil {
		return f.remove(path)
	}
	return os.Remove(path)
}

// Missing index next to established canonical evidence is not an empty index.
// Rebuilding after known loss requires separate conservative locked recovery.
func (f admissionFiles) pendingDirectory(create bool) (string, error) {
	if err := fsutil.CheckPrivateStateDir(f.root); err != nil {
		return "", err
	}
	_, evidenceErr := os.Lstat(filepath.Join(f.root, "admission"))
	if evidenceErr != nil && !errors.Is(evidenceErr, os.ErrNotExist) {
		return "", evidenceErr
	}
	dir := f.root
	for _, part := range []string{"transactions", "grok-admission-v1"} {
		next, err := f.pendingChild(dir, part, create, errors.Is(evidenceErr, os.ErrNotExist))
		if err != nil {
			return "", err
		}
		dir = next
	}
	return dir, nil
}

func (f admissionFiles) pendingChild(parent, part string, create, bootstrap bool) (string, error) {
	next := filepath.Join(parent, part)
	if err := fsutil.CheckPrivateDir(next); err != nil {
		if !create || !errors.Is(err, os.ErrNotExist) || !bootstrap {
			return "", err
		}
		if err := os.Mkdir(next, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		if err := fsutil.CheckPrivateDir(next); err != nil {
			return "", err
		}
	}
	// Re-establish durability after an earlier mkdir/sync failure as well.
	if create {
		if err := f.syncDirectory(parent); err != nil {
			return "", err
		}
	}
	return next, nil
}

func (f admissionFiles) readPending(token string) (admissionPending, error) {
	if !model.IsCanonicalUUID(token) {
		return admissionPending{}, statefile.ErrInvalidData
	}
	dir, err := f.pendingDirectory(false)
	if err != nil {
		return admissionPending{}, err
	}
	f.observed("pending-read")
	b, err := statefile.ReadBytes(filepath.Join(dir, token+".pending"), admissionPendingLimit)
	if err != nil {
		return admissionPending{}, err
	}
	var p admissionPending
	if err := statefile.DecodeStrictRecordJSON(b, &p); err != nil {
		return admissionPending{}, err
	}
	if err := p.validate(); err != nil {
		return admissionPending{}, err
	}
	if p.Token != token {
		return admissionPending{}, statefile.ErrInvalidData
	}
	return p, nil
}
func (f admissionFiles) writePending(p admissionPending) error {
	if err := p.validate(); err != nil {
		return err
	}
	b, err := statefile.EncodeJSON(p, admissionPendingLimit)
	if err != nil {
		return err
	}
	dir, err := f.pendingDirectory(true)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, p.Token+".pending")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return statefile.ErrInvalidFile
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f.observed("pending-write")
	return f.replace(path, b)
}
func (f admissionFiles) pending() ([]admissionPending, error) {
	dir, err := f.pendingDirectory(false)
	if err != nil {
		return nil, err
	}
	f.observed("pending-scan")
	handle, err := os.Open(dir) //nolint:gosec // G304: directory was checked as private beneath this Store root.
	if err != nil {
		return nil, err
	}
	defer handle.Close() //nolint:errcheck // Read-only directory.
	entries, err := handle.ReadDir(admissionScanLimit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > admissionScanLimit {
		return nil, statefile.ErrInvalidData
	}
	var result []admissionPending
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".zalki-config-") {
			continue
		}
		if !strings.HasSuffix(name, ".pending") {
			return nil, statefile.ErrInvalidData
		}
		p, err := f.readPending(strings.TrimSuffix(name, ".pending"))
		if err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, nil
}
func (f admissionFiles) observed(kind string) {
	if f.observe != nil {
		f.observe(kind)
	}
}

func (f admissionFiles) indexOperation(r admissionRecord) error {
	pending, err := f.pending()
	if err != nil {
		return err
	}
	for _, p := range pending {
		if p.Subject != r.Subject {
			continue
		}
		if !p.matches(r) {
			return admissionFailure("evidence_unavailable", nil)
		}
		// Retry the atomic replace to establish durability after a prior sync error.
		return f.writePending(p)
	}
	prior, err := f.read(r.Subject)
	p := admissionPending{Schema: admissionSchema, Subject: r.Subject, Token: r.Operation.Token, Kind: r.Operation.Kind}
	switch {
	case errors.Is(err, os.ErrNotExist):
		p.Absent = true
	case err != nil:
		return err
	case admissionOperationActive(prior.Operation):
		return admissionFailure("evidence_unavailable", nil)
	default:
		p.PreviousBarrier = prior.Barrier
		if prior.Operation != nil {
			p.PreviousOperation = prior.Operation.Token
		}
	}
	return f.writePending(p)
}

// Only a durably terminal matching receipt authorizes unlink. Re-sync the
// directory even on ENOENT: a previous unlink may have returned a sync error.
func (f admissionFiles) finishPending(r admissionRecord) error {
	p, err := f.readPending(r.Operation.Token)
	if errors.Is(err, os.ErrNotExist) {
		dir, dirErr := f.pendingDirectory(false)
		if dirErr != nil {
			return dirErr
		}
		return f.syncDirectory(dir)
	}
	if err != nil {
		return err
	}
	current, err := f.read(p.Subject)
	if err != nil {
		return err
	}
	if !p.matches(current) || admissionOperationActive(current.Operation) {
		return admissionFailure("evidence_unavailable", nil)
	}
	// Terminal bytes may be visible after WriteAtomic's directory-sync error.
	// Establish terminal durability before allowing the guard to disappear.
	canonicalDir, err := f.directory(false)
	if err != nil {
		return err
	}
	if err := f.syncDirectory(canonicalDir); err != nil {
		return err
	}
	dir, err := f.pendingDirectory(false)
	if err != nil {
		return err
	}
	if err := f.unlink(filepath.Join(dir, p.Token+".pending")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return f.syncDirectory(dir)
}

// Reuse the full prior-membership image needed for missing peers. The index alone
// cannot reveal an individually missing pointer for a known active operation.
// Integration must call this before constructing positive admission evidence.
func verifyAdmissionPendingCoverage(files admissionFiles, records []admissionRecord) error {
	for _, r := range records {
		if !admissionOperationActive(r.Operation) {
			continue
		}
		p, err := files.readPending(r.Operation.Token)
		if err != nil || !p.matches(r) {
			return admissionFailure("evidence_unavailable", err)
		}
	}
	return nil
}
