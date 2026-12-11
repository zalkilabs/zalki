package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

const (
	admissionSchema      = 1
	admissionRecordLimit = 128 << 10
	admissionScanLimit   = 8192
)

// Owner is deliberately excluded: a preserved registration keeps its hold when
// it changes process. All operations require the existing journal lock.
type admissionSubject struct {
	Kind       string `json:"kind"`
	Actor      string `json:"actor"`
	Native     string `json:"native"`
	Generation string `json:"generation"`
	Profile    string `json:"profile"`
}

func admissionSubjectOf(v model.Session) admissionSubject {
	profile := v.NativeConfigDir
	if v.Kind == "grok" {
		profile = "" // Core globally keys Grok by native ID; no profile metadata exists.
	}
	return admissionSubject{v.Kind, v.ID, v.NativeID, v.Generation, profile}
}

func (s admissionSubject) valid() bool {
	if s.Kind != "grok" || !model.IsCanonicalUUID(s.Generation) || s.Profile != "" {
		return false
	}
	native, err := canonicalNativeID(s.Native)
	if err != nil || native != s.Native {
		return false
	}
	id := model.DeriveUUID("zalki/native/v1", s.Kind, native)
	if model.IsCanonicalUUID(native) {
		id = native
	}
	return s.Actor == s.Kind+":"+id
}

func (s admissionSubject) filename() string {
	// JSON string-array encoding is unambiguous even when a component contains
	// separators; the full tuple, not a shortened UUID, is hashed.
	b, _ := json.Marshal([]string{s.Kind, s.Actor, s.Native, s.Generation, s.Profile})
	return admissionDigest(b) + ".json"
}

func admissionDigest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func validAdmissionDigest(v string) bool {
	b, err := hex.DecodeString(v)
	return err == nil && len(b) == sha256.Size && strings.ToLower(v) == v
}

type admissionCursor struct {
	Epoch    string `json:"epoch,omitempty"`
	Sequence uint64 `json:"sequence,string,omitempty"`
	EventID  string `json:"event_id,omitempty"`
}

func (c admissionCursor) valid() bool {
	return c == (admissionCursor{}) || (model.IsCanonicalUUID(c.Epoch) && c.Sequence > 0 && model.IsCanonicalUUID(c.EventID))
}
func (c admissionCursor) covers(other admissionCursor) bool {
	return other != (admissionCursor{}) && c.Epoch == other.Epoch && (c.Sequence > other.Sequence || (c.Sequence == other.Sequence && c.EventID == other.EventID))
}

type admissionPublication struct {
	Fingerprint string          `json:"fingerprint"`
	At          admissionCursor `json:"at"`
}

// The operation is recovery coordination inside its subject's own record. A
// terminal abandoned receipt is never a scope guard or a publication grant.
type admissionOperation struct {
	Token       string             `json:"token"`
	Kind        string             `json:"kind"`
	Phase       string             `json:"phase"`
	Proposal    string             `json:"proposal"`
	Before      admissionCursor    `json:"before"`
	PriorOwner  *model.ProcessRef  `json:"prior_owner,omitempty"`
	NextOwner   *model.ProcessRef  `json:"next_owner,omitempty"`
	NextMissing bool               `json:"next_missing,omitempty"`
	ScopeAll    bool               `json:"scope_all,omitempty"`
	Peers       []admissionSubject `json:"peers"`
}

type admissionRecord struct {
	Schema     int               `json:"schema"`
	Subject    admissionSubject  `json:"subject"`
	Build      string            `json:"build"`
	Barrier    string            `json:"barrier"`
	Available  bool              `json:"available"`
	Origin     string            `json:"origin,omitempty"`
	Owner      *model.ProcessRef `json:"owner,omitempty"`
	Missing    bool              `json:"missing,omitempty"`
	Credential string            `json:"credential,omitempty"`
	Checkpoint admissionCursor   `json:"checkpoint"`
	// Receipts survive activity. Retaining active-operation receipts prevents
	// an older replay from overwriting a later hold or authenticated clearance.
	Applied     []string              `json:"applied,omitempty"`
	Publication *admissionPublication `json:"publication,omitempty"`
	Operation   *admissionOperation   `json:"operation,omitempty"`
}

func validAdmissionOwner(v *model.ProcessRef) bool {
	return v == nil || (v.PID > 1 && v.Start != "" && v.Role == "client")
}

func (r admissionRecord) validate() error {
	if err := r.validateHeader(); err != nil {
		return err
	}
	if err := r.validateAvailability(); err != nil {
		return err
	}
	if err := validateAdmissionReceipts(r.Applied); err != nil {
		return err
	}
	if err := r.validatePublication(); err != nil {
		return err
	}
	return validateAdmissionOperation(r.Subject, r.Operation)
}
func (r admissionRecord) validateHeader() error {
	if r.Schema != admissionSchema || !r.Subject.valid() || r.Build == "" || !model.IsCanonicalUUID(r.Barrier) || !validAdmissionOwner(r.Owner) || !r.Checkpoint.valid() {
		return statefile.ErrInvalidData
	}
	return nil
}
func (r admissionRecord) validateAvailability() error {
	if !r.Available {
		if r.Origin != "" || r.Credential != "" {
			return statefile.ErrInvalidData
		}
		return nil
	}
	if (r.Origin != "activity" && r.Origin != "publication") || r.Owner == nil || r.Checkpoint == (admissionCursor{}) || !validAdmissionDigest(r.Credential) || r.Missing {
		return statefile.ErrInvalidData
	}
	return nil
}
func (r admissionRecord) validatePublication() error {
	if p := r.Publication; p != nil {
		if !validAdmissionDigest(p.Fingerprint) || !p.At.valid() || p.At == (admissionCursor{}) {
			return statefile.ErrInvalidData
		}
	} else if r.Origin == "publication" {
		return statefile.ErrInvalidData
	}
	if op := r.Operation; op != nil && op.Kind == "arrival" {
		return validateAdmissionArrivalReceipt(op, r.Publication)
	}
	return nil
}
func validateAdmissionArrivalReceipt(op *admissionOperation, p *admissionPublication) error {
	if op.Phase == "complete" {
		if p == nil || p.Fingerprint != op.Proposal {
			return statefile.ErrInvalidData
		}
		return nil
	}
	if p != nil {
		return statefile.ErrInvalidData
	}
	return nil
}

func validateAdmissionReceipts(tokens []string) error {
	seen := map[string]bool{}
	for _, t := range tokens {
		if !model.IsCanonicalUUID(t) || seen[t] {
			return statefile.ErrInvalidData
		}
		seen[t] = true
	}
	return nil
}

func validateAdmissionOperation(subject admissionSubject, op *admissionOperation) error {
	if op == nil {
		return nil
	}
	if !model.IsCanonicalUUID(op.Token) || !validAdmissionDigest(op.Proposal) || !op.Before.valid() || !validAdmissionOwner(op.PriorOwner) || !validAdmissionOwner(op.NextOwner) {
		return statefile.ErrInvalidData
	}
	switch op.Kind {
	case "arrival", "owner-attachment", "uncertainty":
	default:
		return statefile.ErrInvalidData
	}
	switch op.Phase {
	case "unresolved", "protecting", "complete", "abandoned-unpublished":
	default:
		return statefile.ErrInvalidData
	}
	if op.NextMissing && op.NextOwner != nil {
		return statefile.ErrInvalidData
	}
	if op.Phase == "unresolved" && !op.ScopeAll {
		return statefile.ErrInvalidData
	}
	return validateAdmissionPeers(subject, op.Peers)
}
func validateAdmissionPeers(subject admissionSubject, peers []admissionSubject) error {
	seen := map[admissionSubject]bool{}
	for _, peer := range peers {
		if !peer.valid() || peer == subject || seen[peer] {
			return statefile.ErrInvalidData
		}
		seen[peer] = true
	}
	return nil
}

// Injection is per instance; no global test switches. These helpers never take
// another lock and are not yet wired into registration, grants or reservation.
type admissionFiles struct {
	root    string
	replace func(string, []byte) error
	observe func(string)
	syncDir func(string) error
	remove  func(string) error
}

func admissionFilesFor(s Store) admissionFiles {
	if s.admissionIO != nil {
		files := *s.admissionIO
		files.root = s.dir
		if files.replace == nil {
			files.replace = fsutil.WriteAtomic
		}
		return files
	}
	return admissionFiles{root: s.dir, replace: fsutil.WriteAtomic}
}

func (f admissionFiles) directory(create bool) (string, error) {
	if err := fsutil.CheckPrivateStateDir(f.root); err != nil {
		return "", err
	}
	dir := f.root
	for _, part := range []string{"admission", "grok-v1"} {
		next := filepath.Join(dir, part)
		if create {
			if err := os.Mkdir(next, 0700); err == nil {
				if err := fsutil.SyncDir(dir); err != nil {
					return "", err
				}
			} else if !errors.Is(err, os.ErrExist) {
				return "", err
			}
		}
		if err := fsutil.CheckPrivateDir(next); err != nil {
			return "", err
		}
		dir = next
	}
	return dir, nil
}

func (f admissionFiles) read(s admissionSubject) (admissionRecord, error) {
	if !s.valid() {
		return admissionRecord{}, statefile.ErrInvalidData
	}
	b, err := f.readNamed(s.filename())
	if err != nil {
		return admissionRecord{}, err
	}
	var r admissionRecord
	if err := statefile.DecodeStrictRecordJSON(b, &r); err != nil {
		return admissionRecord{}, err
	}
	if err := r.validate(); err != nil {
		return admissionRecord{}, err
	}
	if r.Subject != s {
		return admissionRecord{}, statefile.ErrInvalidData
	}
	return r, nil
}

func (f admissionFiles) readNamed(name string) ([]byte, error) {
	dir, err := f.directory(false)
	if err != nil {
		return nil, err
	}
	if f.observe != nil {
		f.observe("read")
	}
	return statefile.ReadBytes(filepath.Join(dir, name), admissionRecordLimit)
}

func (f admissionFiles) write(r admissionRecord) error {
	if err := r.validate(); err != nil {
		return err
	}
	// Validate capacity before leaving even a pointer-only obligation.
	if _, err := statefile.EncodeJSON(r, admissionRecordLimit); err != nil {
		return err
	}
	if _, err := f.pendingDirectory(true); err != nil {
		return err
	}
	if admissionOperationActive(r.Operation) {
		if err := f.indexOperation(r); err != nil {
			return err
		}
	}
	if err := f.writeNamed(r.Subject.filename(), r); err != nil {
		return err
	}
	if r.Operation != nil && !admissionOperationActive(r.Operation) {
		return f.finishPending(r)
	}
	return nil
}

func (f admissionFiles) writeNamed(name string, v any) error {
	if !validAdmissionFilename(name) {
		return statefile.ErrInvalidFile
	}
	b, err := statefile.EncodeJSON(v, admissionRecordLimit)
	if err != nil {
		return err
	}
	if _, err := f.pendingDirectory(true); err != nil {
		return err
	}
	dir, err := f.directory(true)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return statefile.ErrInvalidFile
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if f.observe != nil {
		f.observe("write")
	}
	return f.replace(path, b)
}

func validAdmissionFilename(name string) bool {
	return name == "coverage.json" || (strings.HasSuffix(name, ".json") && validAdmissionDigest(strings.TrimSuffix(name, ".json")))
}

// An incomplete scan cannot establish the set of possible peers. Unknown files
// fail the scan; atomic-write leftovers are not committed records.
func (f admissionFiles) records() ([]admissionRecord, error) {
	dir, err := f.directory(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if f.observe != nil {
		f.observe("scan")
	}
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
		return nil, model.NewError(model.CodeUnavailable, "Grok admission evidence reached its capacity")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var records []admissionRecord
	for _, entry := range entries {
		name := entry.Name()
		if name == "coverage.json" || strings.HasPrefix(name, ".zalki-config-") {
			continue
		}
		r, err := f.readEntry(name)
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, nil
}

func (f admissionFiles) readEntry(name string) (admissionRecord, error) {
	if !validAdmissionFilename(name) {
		return admissionRecord{}, statefile.ErrInvalidData
	}
	b, err := f.readNamed(name)
	if err != nil {
		return admissionRecord{}, err
	}
	var r admissionRecord
	if err := statefile.DecodeStrictRecordJSON(b, &r); err != nil {
		return admissionRecord{}, err
	}
	if err := r.validate(); err != nil {
		return admissionRecord{}, err
	}
	if r.Subject.filename() != name {
		return admissionRecord{}, statefile.ErrInvalidData
	}
	return r, nil
}
