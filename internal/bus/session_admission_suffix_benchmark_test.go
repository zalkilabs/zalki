package bus

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func BenchmarkAdmissionRetainedSuffix(b *testing.B) {
	for _, count := range []int{0, 1000, 4000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			fixture := admissionRuntimeBenchmarkFixture(b, 14, false)
			seedAdmissionRetainedSuffix(b, fixture.service.Store, count)
			files := admissionFilesFor(fixture.service.Store)
			counts := &admissionBenchmarkCounts{}
			files.observe = counts.observe
			fixture.service.Store.admissionIO = &files
			var lockHeld time.Duration
			b.ResetTimer()
			for range b.N {
				if err := runAdmissionRuntimePath(b, fixture, "locked-target-admission", "", &lockHeld); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(lockHeld.Nanoseconds())/float64(b.N), "ns/lock-held")
			b.ReportMetric(float64(counts.writes)/float64(b.N), "admission-writes/op")
		})
	}
}

// Setup follows the same retention preparation as the >12,288-event regression.
// Plain materialization is outside timing; this is no additional WAL/crash claim.
func seedAdmissionRetainedSuffix(b *testing.B, store Store, count int) {
	b.Helper()
	for range count {
		writer := commitWriter{dir: store.dir}
		meta, _, err := writer.readMetadata()
		if err != nil {
			b.Fatal(err)
		}
		batch, err := writer.prepareEvents(nil, nil, admissionTestEvent(meta.Last+1, false).Event)
		if err != nil {
			b.Fatal(err)
		}
		for _, put := range batch.Puts[1:] {
			if err := os.WriteFile(filepath.Join(store.dir, put.Path), put.Data, 0600); err != nil {
				b.Fatal(err)
			}
		}
		for _, item := range batch.Deletes {
			if err := os.Remove(filepath.Join(store.dir, item.Path)); err != nil {
				b.Fatal(err)
			}
		}
	}
}
