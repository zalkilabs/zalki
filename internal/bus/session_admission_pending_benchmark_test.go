package bus

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// This deliberately measures ONLY the post-reconciliation pointer/target path.
// Complete prior-membership comparison is measured separately.
// Positive evidence here is a fixture input, not a production cache or bypass.
func BenchmarkAdmissionPendingHotLookup(b *testing.B) {
	for _, count := range []int{10, 14, 100, 1000, 4096} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			f, a := admissionPendingBenchmarkFixture(b, count)
			for _, kind := range []string{"grok", "non-grok", "authenticated-clear", "available-activity"} {
				b.Run(kind, func(b *testing.B) { benchmarkAdmissionPendingHotLookup(b, f, a, kind) })
			}
		})
	}
}
func admissionPendingBenchmarkFixture(b *testing.B, count int) (admissionFiles, model.Session) {
	b.Helper()
	root := filepath.Join(b.TempDir(), "state")
	if err := os.Mkdir(root, 0700); err != nil {
		b.Fatal(err)
	}
	f := admissionFilesFor(StoreAt(root))
	a := admissionTestSession()
	r := newHeldAdmission(admissionSubjectOf(a), a.Owner, admissionTestBuild)
	if err := f.write(r); err != nil {
		b.Fatal(err)
	}
	if err := clearAdmissionLocked(f, captureAdmissionActivity(a, r.Barrier), a, admissionTestCursor(1), admissionTestBuild); err != nil {
		b.Fatal(err)
	}
	dir, err := f.directory(false)
	if err != nil {
		b.Fatal(err)
	}
	// Setup-only synthetic terminal history: no crash/durability claim from
	// these files; production IO is unchanged. Avoid thousands of setup fsyncs.
	for i := 1; i < count; i++ {
		v := admissionTestSession()
		r := newHeldAdmission(admissionSubjectOf(v), v.Owner, admissionTestBuild)
		r.Missing = true
		r.Operation = &admissionOperation{Token: newID(), Kind: "arrival", Phase: "complete", Proposal: admissionProposal(v), Peers: []admissionSubject{}}
		r.Publication = &admissionPublication{Fingerprint: admissionProposal(v), At: admissionTestCursor(1)}
		data, err := statefile.EncodeJSON(r, admissionRecordLimit)
		if err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, r.Subject.filename()), data, 0600); err != nil {
			b.Fatal(err)
		}
	}
	return f, a
}
func benchmarkAdmissionPendingHotLookup(b *testing.B, files admissionFiles, a model.Session, kind string) {
	b.Helper()
	counts := map[string]uint64{}
	files.observe = func(kind string) { counts[kind]++ }
	store := StoreAt(files.root)
	var held time.Duration
	if kind == "non-grok" {
		a.Kind = "codex"
	}
	b.ResetTimer()
	for range b.N {
		if kind == "authenticated-clear" {
			b.StopTimer()
			prepareAdmissionClearBenchmark(b, files, a)
			b.StartTimer()
		}
		err := store.locked(func() error {
			start := time.Now()
			var err error
			if kind == "authenticated-clear" || kind == "available-activity" {
				var r admissionRecord
				r, err = files.read(admissionSubjectOf(a))
				if err == nil {
					err = clearAdmissionLocked(files, captureAdmissionActivity(a, r.Barrier), a, admissionTestCursor(1), admissionTestBuild)
				}
			} else {
				err = checkAdmissionLocked(files, a, admissionTestBuild, currentAdmissionEvidence{true})
			}
			held += time.Since(start)
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(held.Nanoseconds())/float64(b.N), "ns/lock-held")
	for _, metric := range []string{"read", "write", "scan", "pending-read", "pending-write", "pending-scan"} {
		b.ReportMetric(float64(counts[metric])/float64(b.N), metric+"/op")
	}
}

// A held restoration and a repeated healthy call are separate cells. Preparing
// the next hold is fixture setup, excluded from the timed clear and IO counters.
func prepareAdmissionClearBenchmark(b *testing.B, files admissionFiles, current model.Session) {
	b.Helper()
	files.observe = nil
	if err := applyAdmissionHoldLocked(files, admissionSubjectOf(current), current.Owner, newID(), admissionTestBuild); err != nil {
		b.Fatal(err)
	}
}
