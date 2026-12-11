package bus

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/codex"
	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
	"github.com/zalkilabs/zalki/internal/statefile"
)

type admissionRuntimeBenchmark struct {
	service             *Service
	from, target, other model.Session
	key, targetKey      string
}

func admissionRuntimeBenchmarkFixture(b *testing.B, count int, cold bool) admissionRuntimeBenchmark {
	b.Helper()
	profile := b.TempDir()
	b.Setenv("GROK_HOME", profile)
	clients := []agent.Adapter{grok.New(), stubCodexAdapter{}}
	if cold {
		clients[1] = codex.New(false, "")
	}
	registry, err := agent.NewRegistry(clients...)
	if err != nil {
		b.Fatal(err)
	}
	store := StoreAt(filepath.Join(b.TempDir(), "state"), WithRegistry(registry))
	from, key, err := store.Register("codex", newID(), "/fixture", nil)
	if err != nil {
		b.Fatal(err)
	}
	other, _, err := store.Register("codex", newID(), "/fixture", nil)
	if err != nil {
		b.Fatal(err)
	}
	if cold {
		if err := store.Update(other.ID, model.StateApproval, false); err != nil {
			b.Fatal(err)
		}
	}
	info, err := procwatch.Read(os.Getpid())
	if err != nil {
		b.Fatal(err)
	}
	native := newID()
	raw, err := json.Marshal([]map[string]any{{"session_id": native, "pid": info.PID, "pid_start": info.Start}})
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "active_sessions.json"), raw, 0600); err != nil {
		b.Fatal(err)
	}
	target, targetKey, err := store.Register("grok", native, "/fixture", nil)
	if err != nil {
		b.Fatal(err)
	}
	files := admissionFilesFor(store)
	dir, err := files.directory(false)
	if err != nil {
		b.Fatal(err)
	}
	// Setup-only complete historical subjects; no fixture fsync is timed. They
	// retain confirmed absence, so this measures the accepted v0.1.0 history cost.
	for n := 1; n < count; n++ {
		v := admissionTestSession()
		r := newHeldAdmission(admissionSubjectOf(v), v.Owner, admissionBuild())
		r.Missing = true
		data, err := statefile.EncodeJSON(r, admissionRecordLimit)
		if err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, r.Subject.filename()), data, 0600); err != nil {
			b.Fatal(err)
		}
	}
	return admissionRuntimeBenchmark{&Service{Store: store}, from, target, other, key, targetKey}
}
func BenchmarkAdmissionRuntimePaths(b *testing.B) {
	for _, count := range []int{14, 100, 1000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			for _, path := range []string{"grok-new-send", "non-grok-new-send", "locked-target-admission", "healthy-authenticated-call", "held-authenticated-clear", "grok-hook", "cold-cli-send"} {
				b.Run(path, func(b *testing.B) { benchmarkAdmissionRuntimePath(b, count, path) })
			}
		})
	}
}
func benchmarkAdmissionRuntimePath(b *testing.B, count int, path string) {
	b.Helper()
	if path == "cold-cli-send" && os.Getenv("ZALKI_TEST_BINARY") == "" {
		b.Skip("candidate CLI binary not provided")
	}
	fixture := admissionRuntimeBenchmarkFixture(b, count, path == "cold-cli-send")
	service := fixture.service

	files := admissionFilesFor(service.Store)
	counts := &admissionBenchmarkCounts{}
	files.observe = counts.observe
	var lockHeld time.Duration
	var syncCost time.Duration
	var syncs int
	files.syncDir = func(path string) error {
		start := time.Now()
		err := fsutil.SyncDir(path)
		syncCost += time.Since(start)
		syncs++
		return err
	}
	service.Store.admissionIO = &files
	hook := `{"hook_event_name":"PostToolUse","session_id":"` + fixture.target.NativeID + `","cwd":"/fixture","tool_name":"Read"}`
	b.ResetTimer()
	for range b.N {
		if path == "held-authenticated-clear" {
			b.StopTimer()
			plain := admissionFilesFor(fixture.service.Store)
			plain.observe = nil
			plain.syncDir = nil
			if err := applyAdmissionHoldLocked(plain, admissionSubjectOf(fixture.target), fixture.target.Owner, newID(), admissionBuild()); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
		}
		err := runAdmissionRuntimePath(b, fixture, path, hook, &lockHeld)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if path == "locked-target-admission" {
		b.ReportMetric(float64(lockHeld.Nanoseconds())/float64(b.N), "ns/lock-held")
	}
	if path == "cold-cli-send" {
		return
	} // Parent IO counters cannot measure child-process IO.
	b.ReportMetric(float64(syncCost.Nanoseconds())/float64(b.N), "ns/admission-dirsync")
	b.ReportMetric(float64(syncs)/float64(b.N), "dirsync/op")
	b.ReportMetric(float64(counts.scans)/float64(b.N), "history-scans/op")
	b.ReportMetric(float64(counts.writes)/float64(b.N), "admission-writes/op")
}

func runAdmissionRuntimePath(b *testing.B, fixture admissionRuntimeBenchmark, path, hook string, lockHeld *time.Duration) error {
	b.Helper()
	service := fixture.service
	var err error
	switch path {
	case "grok-new-send", "non-grok-new-send":
		to := fixture.target.ID
		if path == "non-grok-new-send" {
			to = fixture.other.ID
		}
		_, err = service.Send(b.Context(), SendRequest{Actor: fixture.from.ID, Capability: fixture.key, To: to, MessageID: newID(), Body: "timing fixture"})
	case "cold-cli-send":
		request, _ := json.Marshal(map[string]string{"actor": fixture.target.ID, "to": fixture.other.ID, "message_id": newID(), "body": "cold CLI timing fixture"})
		cmd := exec.CommandContext(b.Context(), os.Getenv("ZALKI_TEST_BINARY"), "--state", service.Store.dir, "--log-level", "off", "send")
		cmd.Env = append(os.Environ(), "ZALKI_CAPABILITY="+fixture.targetKey)
		cmd.Stdin = bytes.NewReader(request)
		var output []byte
		output, err = cmd.CombinedOutput()
		if err != nil {
			b.Fatalf("cold CLI: %v: %s", err, output)
		}
	case "locked-target-admission":
		err = service.Store.locked(func() error {
			start := time.Now()
			err := checkDestinationAdmission(service.Store, fixture.target)
			*lockHeld += time.Since(start)
			return err
		})
	case "grok-hook":
		err = service.Hook(b.Context(), "grok", strings.NewReader(hook), io.Discard)
	default:
		err = service.ObserveActivity(fixture.target.ID, fixture.targetKey)
	}
	return err
}
