package codex

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

var _ agent.BackgroundServerAdapter = Adapter{}

// daemonProcess and daemonExecutable are replaced by tests.
var (
	daemonProcess    = procwatch.Read
	daemonExecutable = procwatch.Executable
)

const (
	daemonProgram     = "codex"
	daemonRecordLimit = 64 << 10
)

// daemonRecordNames are Codex's names for the daemon PID file. An install that
// an older Codex set up keeps the second one.
var daemonRecordNames = []string{"daemon.pid", "app-server.pid"}

// daemonRecord is the part of Codex's app-server daemon PID file that Zalki reads.
// Started is local text in the writer's locale; Identity has no locale or zone.
type daemonRecord struct {
	PID      int    `json:"pid"`
	Started  string `json:"processStartTime"`
	Identity *struct {
		Seconds      *int64 `json:"startSeconds"`
		Microseconds *int64 `json:"startMicroseconds"`
	} `json:"processIdentity"`
}

// BackgroundServer reports Codex's app-server daemon, which starts the Zalki
// servers of the threads it runs. The daemon is confirmed only when the process
// named in the PID file is this user's codex program with the recorded start
// time. A record of a process that is gone counts as no daemon.
func (a Adapter) BackgroundServer() (agent.BackgroundServer, bool) {
	server := agent.BackgroundServer{Program: daemonProgram, Restart: []string{daemonProgram, "app-server", "daemon", "restart"}, Resume: "codex resume"}
	record, err := findDaemonRecord(a.ConfigDir())
	if errors.Is(err, os.ErrNotExist) {
		return server, false
	}
	if err != nil {
		return server, true
	}
	info, err := daemonProcess(record.PID)
	if procwatch.Gone(err) || info.Zombie {
		return server, false
	}
	if err == nil && confirmedDaemon(info, record) {
		server.PID = record.PID
	}
	return server, true
}

// findDaemonRecord reads the first PID file that is there.
func findDaemonRecord(home string) (record daemonRecord, err error) {
	for _, name := range daemonRecordNames {
		record, err = readDaemonRecord(filepath.Join(home, "app-server-daemon", name))
		if !errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	return record, err
}

func readDaemonRecord(path string) (daemonRecord, error) {
	var record daemonRecord
	file, err := os.Open(path) //nolint:gosec // G304: a fixed file name in the user's Codex folder
	if err != nil {
		return record, err
	}
	defer file.Close() //nolint:errcheck // Read-only.
	raw, err := io.ReadAll(io.LimitReader(file, daemonRecordLimit))
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return record, err
	}
	if record.PID <= 1 {
		return record, errors.New("the daemon record names no process")
	}
	return record, nil
}

func confirmedDaemon(info procwatch.Info, record daemonRecord) bool {
	if int64(info.UID) != int64(os.Getuid()) || !startedAt(info.Start, record) {
		return false
	}
	path, err := daemonExecutable(record.PID)
	return err == nil && filepath.Base(path) == daemonProgram
}
