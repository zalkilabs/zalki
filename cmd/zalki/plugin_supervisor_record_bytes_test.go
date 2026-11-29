package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

// These fixtures are the bytes written by the supervisor to its private state.
const recordFixtureInstallation = "d310a1a0-aaaa-4bbb-8ccc-000000000001"

func TestPluginRunStateRecordBytes(t *testing.T) {
	for _, name := range []string{"active", "backoff", "stopped"} {
		t.Run(name, func(t *testing.T) {
			file := name + ".run.json"
			want := readSupervisorRecordBytes(t, filepath.Join("testdata", "supervisor_records", file))
			root := seedSupervisorRecord(t, file, want)
			loaded, err := loadRunState(root, name, recordFixtureInstallation)
			if err != nil {
				t.Fatal(err)
			}
			output := newSupervisorRecordDir(t)
			if err := saveRunState(output, name, loaded); err != nil {
				t.Fatal(err)
			}
			got := readSupervisorRecordBytes(t, filepath.Join(output, "plugins", file))
			if !bytes.Equal(got, want) {
				t.Fatalf("run-state bytes = %q, want %q", got, want)
			}
		})
	}
}

func TestPluginRestartRequestRecordBytes(t *testing.T) {
	for _, name := range []string{"active", "stopped"} {
		t.Run(name, func(t *testing.T) { checkRestartRequestBytes(t, name) })
	}
}

func checkRestartRequestBytes(t *testing.T, name string) {
	t.Helper()
	file := name + ".restart.json"
	fixtures := filepath.Join("testdata", "supervisor_records")
	want := readSupervisorRecordBytes(t, filepath.Join(fixtures, file))
	input := seedSupervisorRecord(t, file, want)
	original := mustLoadRestartRecord(t, input, name)

	runFile := name + ".run.json"
	output := seedSupervisorRecord(t, runFile, readSupervisorRecordBytes(t, filepath.Join(fixtures, runFile)))
	status := pluginfeed.PluginFeedStatus{ID: recordFixtureInstallation, Epoch: original.Epoch, Revision: original.Revision}
	local := original.RequestedAt.In(time.FixedZone("fixture", 2*60*60))
	if err := requestRestart(output, name, status, local); err != nil {
		t.Fatal(err)
	}
	got := readSupervisorRecordBytes(t, filepath.Join(output, "plugins", file))
	written := mustLoadRestartRecord(t, output, name)

	// A new request gets a fresh nonce. Compare every other byte as written.
	got = bytes.Replace(got, restartNonceBytes(written.Nonce), restartNonceBytes(original.Nonce), 1)
	if !bytes.Equal(got, want) {
		t.Fatalf("restart request bytes = %q, want %q", got, want)
	}
}

func mustLoadRestartRecord(t *testing.T, root, name string) restartRequest {
	t.Helper()
	record, ok, err := loadRestartRequest(root, name)
	if err != nil || !ok {
		t.Fatalf("load restart request %s: present = %t, error = %v", name, ok, err)
	}
	return record
}

func restartNonceBytes(nonce string) []byte {
	return []byte(`"nonce":"` + nonce + `"`)
}

func newSupervisorRecordDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func seedSupervisorRecord(t *testing.T, name string, raw []byte) string {
	t.Helper()
	root := newSupervisorRecordDir(t)
	if err := os.WriteFile(filepath.Join(root, "plugins", name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func readSupervisorRecordBytes(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
