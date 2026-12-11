package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

func TestAdmissionStoreExactIdentityAndStrictCodec(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	r := admissionWriteHeld(t, f, a)
	before, err := f.readNamed(r.Subject.filename())
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(before, &raw); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"schema", "unknown", "subject"} {
		t.Run(field, func(t *testing.T) {
			runAdmissionCodecField(t, f, a, r, raw, field)
		})
	}
	if err := f.write(r); err != nil {
		t.Fatal(err)
	}
	profile := a
	profile.NativeConfigDir = "/other/grok"
	if admissionSubjectOf(profile) != admissionSubjectOf(a) {
		t.Fatal("Grok empty profile was not canonical across core metadata copies")
	}
	invalid := r.Subject
	invalid.Profile = "/noncanonical-grok-profile"
	if _, err := f.read(invalid); err == nil {
		t.Fatal("nonempty Grok profile accepted by the sidecar codec")
	}
}

func TestAdmissionStoreRefusesSymlinkParentsAndFiles(t *testing.T) {
	for _, parent := range []bool{false, true} {
		t.Run(strconv.FormatBool(parent), func(t *testing.T) {
			runAdmissionSymlinkCase(t, parent)
		})
	}
}

func TestAdmissionCapacityFailurePrecedesPeerMutation(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	original := admissionWriteHeld(t, f, a)
	before, err := f.readNamed(original.Subject.filename())
	if err != nil {
		t.Fatal(err)
	}
	b := admissionTestSession()
	peers := make([]admissionSubject, 0, 700)
	for range 700 {
		peers = append(peers, admissionSubjectOf(admissionTestSession()))
	}
	_, err = prepareAdmissionArrivalLocked(f, b, peers, false, admissionTestCursor(1), admissionTestBuild)
	var size *statefile.SizeError
	if !errors.As(err, &size) {
		t.Fatalf("capacity error missing: %v", err)
	}
	after, err := f.readNamed(original.Subject.filename())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("peer changed before capacity validation")
	}
	if _, err := f.read(admissionSubjectOf(b)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("oversized arrival published")
	}
}

func TestAdmissionSubjectFileCannotBeReboundAndBadScanFails(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	r := admissionWriteHeld(t, f, a)
	b := admissionTestSession()
	dir, err := f.directory(false)
	if err != nil {
		t.Fatal(err)
	}
	original, err := f.readNamed(r.Subject.filename())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, admissionSubjectOf(b).filename()), original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.read(admissionSubjectOf(b)); err == nil {
		t.Fatal("rebound file accepted")
	}
	if _, err := f.records(); err == nil {
		t.Fatal("partial scan accepted")
	}
	if err := os.WriteFile(filepath.Join(dir, r.Subject.filename()), []byte(strings.Repeat(" ", admissionRecordLimit+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.read(r.Subject); err == nil {
		t.Fatal("oversized read accepted")
	}
}

func TestAdmissionCompleteArrivalRequiresItsPublicationReceipt(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	r := newHeldAdmission(admissionSubjectOf(a), a.Owner, admissionTestBuild)
	r.Operation = &admissionOperation{Token: newID(), Kind: "arrival", Phase: "complete", Proposal: admissionProposal(a), Peers: []admissionSubject{}}
	if err := f.write(r); err == nil {
		t.Fatal("terminal arrival with no publication proof accepted")
	}
	r.Publication = &admissionPublication{Fingerprint: admissionDigest([]byte("wrong")), At: admissionTestCursor(1)}
	if err := f.write(r); err == nil {
		t.Fatal("terminal arrival with mismatched proof accepted")
	}
}

func runAdmissionSymlinkCase(t *testing.T, parent bool) {
	t.Helper()
	f := admissionTestFiles(t)
	a := admissionTestSession()
	r := newHeldAdmission(admissionSubjectOf(a), a.Owner, admissionTestBuild)
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "sentinel")
	if err := os.WriteFile(sentinel, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if parent {
		if err := os.Symlink(outside, filepath.Join(f.root, "admission")); err != nil {
			t.Fatal(err)
		}
	} else {
		dir, err := f.directory(true)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(sentinel, filepath.Join(dir, r.Subject.filename())); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.write(r); err == nil {
		t.Fatal("symlink write accepted")
	}
	if _, err := f.read(r.Subject); err == nil {
		t.Fatal("symlink read accepted")
	}
	b, err := os.ReadFile(sentinel)
	if err != nil || string(b) != "unchanged" {
		t.Fatal("outside data changed")
	}
}

func runAdmissionCodecField(t *testing.T, f admissionFiles, a model.Session, r admissionRecord, raw map[string]any, field string) {
	t.Helper()
	copyFields := map[string]any{}
	for k, v := range raw {
		copyFields[k] = v
	}
	switch field {
	case "schema":
		copyFields[field] = 99
	case "unknown":
		copyFields[field] = true
	case "subject":
		copyFields[field] = nil
	}
	b, err := json.Marshal(copyFields)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := f.directory(false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, r.Subject.filename()), b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.read(r.Subject); err == nil {
		t.Fatal("untrusted record accepted")
	}
	admissionAvailable(t, f, a, false)
}
