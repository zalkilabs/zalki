package codex

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/procwatch"
)

type daemonCase struct {
	name, record, executable string
	file                     string // the PID file's name; daemon.pid when empty
	info                     procwatch.Info
	err                      error
	found                    bool
	pid                      int
}

func daemonCases(started time.Time) []daemonCase {
	good := procwatch.Info{PID: 4242, UID: uint32(os.Getuid()), Start: strconv.FormatInt(started.Unix(), 10) + ".000001"} // #nosec G115 -- a uid fits.
	record := `{"pid":4242,"processStartTime":"` + started.Format(time.ANSIC) + `"}`
	confirmed := 4242
	if runtime.GOOS != "darwin" {
		confirmed = 0 // start times are compared on macOS only
	}
	other, zombie, later := good, good, good
	other.UID++
	zombie.Zombie = true
	later.Start = strconv.FormatInt(started.Unix()+5, 10) + ".000001"
	return []daemonCase{
		{name: "confirmed", record: record, info: good, executable: "/pkg/bin/codex", found: true, pid: confirmed},
		{name: "no record"},
		{name: "a record that cannot be read", record: "{", found: true},
		{name: "a record that names no process", record: `{"pid":0}`, found: true},
		{name: "the process is gone", record: record, err: syscall.ESRCH},
		{name: "a zombie", record: record, info: zombie},
		{name: "cannot inspect", record: record, err: errors.New("unknown"), found: true},
		{name: "another user", record: record, info: other, executable: "/pkg/bin/codex", found: true},
		{name: "another start time", record: record, info: later, executable: "/pkg/bin/codex", found: true},
		{name: "another program", record: record, info: good, executable: "/bin/sleep", found: true},
		{name: "the name an older install keeps", file: "app-server.pid", record: record, info: good, executable: "/pkg/bin/codex", found: true, pid: confirmed},
		{name: "a native identity with text of another locale", record: identityRecord(started.Unix(), "Mo 7 Dez 02:00:00 2026"), info: good, executable: "/pkg/bin/codex", found: true, pid: confirmed},
		{name: "another native identity", record: identityRecord(started.Unix()+5, started.Format(time.ANSIC)), info: good, executable: "/pkg/bin/codex", found: true},
	}
}

func identityRecord(seconds int64, text string) string {
	return `{"pid":4242,"processStartTime":"` + text + `","processIdentity":{"bootId":"b","uniqueId":1,"startSeconds":` +
		strconv.FormatInt(seconds, 10) + `,"startMicroseconds":1}}`
}

func TestTheBackgroundServerIsConfirmedOnlyAsThisUsersDaemon(t *testing.T) {
	for _, c := range daemonCases(time.Now().Truncate(time.Second)) {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("CODEX_HOME", root)
			if c.record != "" {
				writeDaemonRecord(t, root, c.file, c.record)
			}
			useDaemonProcess(t, c)
			server, found := Adapter{}.BackgroundServer()
			if found != c.found || server.PID != c.pid {
				t.Fatalf("found %v pid %d, want %v %d", found, server.PID, c.found, c.pid)
			}
		})
	}
}

func writeDaemonRecord(t *testing.T, root, name, record string) {
	t.Helper()
	dir := filepath.Join(root, "app-server-daemon")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if name == "" {
		name = "daemon.pid"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
}

func useDaemonProcess(t *testing.T, c daemonCase) {
	t.Helper()
	read, executable := daemonProcess, daemonExecutable
	t.Cleanup(func() { daemonProcess, daemonExecutable = read, executable })
	daemonProcess = func(int) (procwatch.Info, error) { return c.info, c.err }
	daemonExecutable = func(int) (string, error) { return c.executable, nil }
}
