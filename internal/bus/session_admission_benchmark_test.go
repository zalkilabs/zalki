package bus

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

type admissionBenchmarkCounts struct{ reads, writes, scans uint64 }

func (c *admissionBenchmarkCounts) observe(kind string) {
	switch kind {
	case "read":
		c.reads++
	case "write":
		c.writes++
	case "scan":
		c.scans++
	}
}

func admissionBenchmarkFixture(b *testing.B, count int) (admissionFiles, model.Session) {
	b.Helper()
	root := filepath.Join(b.TempDir(), "state")
	if err := os.Mkdir(root, 0700); err != nil {
		b.Fatal(err)
	}
	f := admissionFilesFor(StoreAt(root))
	a := admissionTestSession()
	for i := 0; i < count; i++ {
		v := admissionTestSession()
		if i == 0 {
			v = a
		}
		r := newHeldAdmission(admissionSubjectOf(v), v.Owner, admissionTestBuild)
		r.Operation = &admissionOperation{Token: newID(), Kind: "arrival", Phase: "complete", Proposal: admissionProposal(v), Peers: []admissionSubject{}}
		r.Publication = &admissionPublication{Fingerprint: admissionProposal(v), At: admissionTestCursor(1)}
		if err := f.write(r); err != nil {
			b.Fatal(err)
		}
	}
	r, err := f.read(admissionSubjectOf(a))
	if err != nil {
		b.Fatal(err)
	}
	if err := clearAdmissionLocked(f, captureAdmissionActivity(a, r.Barrier), a, admissionTestCursor(1), admissionTestBuild); err != nil {
		b.Fatal(err)
	}
	return f, a
}

func BenchmarkAdmissionPolicy(b *testing.B) {
	for _, count := range []int{10, 100, 1000, 4096} {
		b.Run(strconv.Itoa(count), func(b *testing.B) { benchmarkAdmissionPolicy(b, count) })
	}
}
func benchmarkAdmissionPolicy(b *testing.B, count int) {
	b.Helper()
	f, a := admissionBenchmarkFixture(b, count)
	c := &admissionBenchmarkCounts{}
	f.observe = c.observe
	store := StoreAt(f.root)
	var held time.Duration
	b.ResetTimer()
	for range b.N {
		err := store.locked(func() error {
			start := time.Now()
			err := checkAdmissionLocked(f, a, admissionTestBuild, currentAdmissionEvidence{true})
			held += time.Since(start)
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	reportAdmissionBenchmark(b, c, held)
}

func BenchmarkAdmissionUnfinishedRecovery(b *testing.B) {
	for _, count := range []int{10, 100, 1000, 4096} {
		b.Run(strconv.Itoa(count), func(b *testing.B) { benchmarkAdmissionUnfinished(b, count) })
	}
}
func benchmarkAdmissionUnfinished(b *testing.B, count int) {
	b.Helper()
	f, a := admissionBenchmarkFixture(b, count)
	store := StoreAt(f.root)
	peer, arrival := admissionTestSession(), admissionTestSession()
	peer.Owner = &model.ProcessRef{PID: 2345, Start: "recovery-group", Role: "client"}
	arrival.Owner = copyAdmissionOwner(peer.Owner)
	c := &admissionBenchmarkCounts{}
	var held time.Duration
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		f.observe = nil
		if err := f.write(newHeldAdmission(admissionSubjectOf(peer), peer.Owner, admissionTestBuild)); err != nil {
			b.Fatal(err)
		}
		pending := newHeldAdmission(admissionSubjectOf(arrival), arrival.Owner, admissionTestBuild)
		pending.Operation = &admissionOperation{Token: pending.Barrier, Kind: "arrival", Phase: "protecting", Proposal: admissionProposal(arrival), NextOwner: copyAdmissionOwner(arrival.Owner), Peers: []admissionSubject{admissionSubjectOf(peer)}}
		if err := f.write(pending); err != nil {
			b.Fatal(err)
		}
		f.observe = c.observe
		b.StartTimer()
		err := store.locked(func() error {
			start := time.Now()
			view := admissionUnpublishedRecovery{pending.Subject, true, true, []admissionSubject{admissionSubjectOf(peer)}}
			if err := resolveUnpublishedAdmissionLocked(f, view, admissionTestBuild); err != nil {
				return err
			}
			err := checkAdmissionLocked(f, a, admissionTestBuild, currentAdmissionEvidence{true})
			held += time.Since(start)
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	reportAdmissionBenchmark(b, c, held)
}
func reportAdmissionBenchmark(b *testing.B, c *admissionBenchmarkCounts, held time.Duration) {
	b.Helper()
	n := float64(b.N)
	b.ReportMetric(float64(c.reads)/n, "reads/op")
	b.ReportMetric(float64(c.writes)/n, "writes/op")
	b.ReportMetric(float64(c.scans)/n, "scans/op")
	b.ReportMetric(float64(held.Nanoseconds())/n, "ns/lock-held")
}
