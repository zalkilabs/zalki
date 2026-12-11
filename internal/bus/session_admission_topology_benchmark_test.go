package bus

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// Measure the frozen prior-membership comparison independently of pending lookup.
// The many completed subjects have already observed absence; only A/B remain live.
// No in-memory positive cache is shared between calls, including the cold CLI cell.
func BenchmarkAdmissionTopologyComparison(b *testing.B) {
	for _, count := range []int{10, 14, 100, 1000, 4096} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			f, a, peer := admissionTopologyBenchmarkFixture(b, count)
			for _, cold := range []bool{false, true} {
				for _, scenario := range []string{"unchanged", "unexplained-missing", "owner-move", "proven-retirement"} {
					name := "warm/"
					if cold {
						name = "cold-cli/"
					}
					b.Run(name+scenario, func(b *testing.B) { benchmarkAdmissionTopologyComparison(b, f, a, peer, cold, scenario) })
				}
			}
		})
	}
}

func admissionTopologyBenchmarkFixture(b *testing.B, count int) (admissionFiles, model.Session, model.Session) {
	b.Helper()
	root := filepath.Join(b.TempDir(), "state")
	if err := os.Mkdir(root, 0700); err != nil {
		b.Fatal(err)
	}
	f := admissionFilesFor(StoreAt(root))
	a, peer := admissionTestSession(), admissionTestSession()
	for i := 0; i < count; i++ {
		v := admissionTestSession()
		switch i {
		case 0:
			v = a
		case 1:
			v = peer
		}
		r := newHeldAdmission(admissionSubjectOf(v), v.Owner, admissionTestBuild)
		r.Missing = i > 1
		r.Operation = &admissionOperation{Token: newID(), Kind: "arrival", Phase: "complete", Proposal: admissionProposal(v), Peers: []admissionSubject{}}
		r.Publication = &admissionPublication{Fingerprint: admissionProposal(v), At: admissionTestCursor(1)}
		if err := f.write(r); err != nil {
			b.Fatal(err)
		}
	}
	return f, a, peer
}

func benchmarkAdmissionTopologyComparison(b *testing.B, files admissionFiles, a, peer model.Session, cold bool, scenario string) {
	b.Helper()
	rows := []model.Session{a, peer}
	wantChange := 0
	switch scenario {
	case "unexplained-missing":
		rows = rows[:1]
		wantChange = 1
	case "owner-move":
		rows[1].Owner = &model.ProcessRef{PID: 2345, Start: "observed-move", Role: "client"}
		wantChange = 1
	case "proven-retirement":
		// A retained, authoritatively retired row is present. It is not an
		// unexplained disappearance and cannot earn a publication grant.
		rows[1].Retired = true
	}
	c := &admissionBenchmarkCounts{}
	files.observe = c.observe
	store := StoreAt(files.root)
	var held time.Duration
	b.ResetTimer()
	for range b.N {
		f, currentStore := files, store
		if cold {
			currentStore = StoreAt(files.root)
			f = admissionFilesFor(currentStore)
			f.observe = c.observe
		}
		err := currentStore.locked(func() error {
			start := time.Now()
			records, err := f.records()
			if err != nil {
				return err
			}
			plan, err := planAdmissionTopology(records, rows, true)
			held += time.Since(start)
			if err == nil && len(plan.changes) != wantChange {
				b.Fatalf("scenario %s: changes=%d want=%d", scenario, len(plan.changes), wantChange)
			}
			if wantChange != 0 && !admissionContains(plan.peers, admissionSubjectOf(a)) {
				b.Fatal("observable peer discrepancy failed to protect A")
			}
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	reportAdmissionBenchmark(b, c, held)
}
