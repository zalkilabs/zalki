package grok

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// activeSessionsFile is the client's own list of the chats that are open: one row for each,
// removed when the chat ends. It is the one place where a chat id and its process meet.
const activeSessionsFile = "active_sessions.json"

// maxSessionsFile bounds what is read of the client's file.
const maxSessionsFile = 1 << 20

type activeRow struct {
	SessionID string `json:"session_id"`
	PID       int    `json:"pid"`
}

// openChat says whether the client lists the chat with a process that is running now: the row
// exists and its process is alive, not a zombie, and belongs to this user. The chat id is public
// (any process of the user can read the file), so this is not a proof of identity; it only stops
// an id that is not an open chat from registering one.
func openChat(dir, id string) bool {
	if dir == "" || id == "" {
		return false
	}
	rows, ok := readRows(filepath.Join(dir, activeSessionsFile))
	if !ok {
		return false
	}
	for _, row := range rows {
		if strings.EqualFold(row.SessionID, id) && runningHere(row.PID) {
			return true
		}
	}
	return false
}

// ownerOf is the process of an open chat as the client lists it, with the start fingerprint of that
// process read now. The chat id is public and so is the row, so this names the process the client says
// the chat runs in; core checks it again before it records it. It is nil when the chat is not open.
func ownerOf(dir, id string) *model.ProcessRef {
	if dir == "" || id == "" {
		return nil
	}
	rows, ok := readRows(filepath.Join(dir, activeSessionsFile))
	if !ok {
		return nil
	}
	for _, row := range rows {
		if !strings.EqualFold(row.SessionID, id) || row.PID <= 1 {
			continue
		}
		if info, err := procwatch.Read(row.PID); err == nil && !info.Zombie && info.UID == uint32(os.Getuid()) && info.Start != "" { //nolint:gosec // G115: Getuid is a Unix uid and fits uint32.
			return &model.ProcessRef{PID: info.PID, Start: info.Start, Role: ownerRole}
		}
	}
	return nil
}

func readRows(path string) ([]activeRow, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSessionsFile {
		return nil, false
	}
	file, err := os.Open(path) //nolint:gosec // G304: the path is in the client's folder.
	if err != nil {
		return nil, false
	}
	defer file.Close() //nolint:errcheck // Read-only.
	raw, err := io.ReadAll(io.LimitReader(file, maxSessionsFile+1))
	if err != nil || len(raw) > maxSessionsFile {
		return nil, false
	}
	var rows []activeRow
	if json.Unmarshal(raw, &rows) != nil {
		return nil, false
	}
	return rows, true
}

func runningHere(pid int) bool {
	if pid <= 1 {
		return false
	}
	info, err := procwatch.Read(pid)
	return err == nil && !info.Zombie && info.UID == uint32(os.Getuid()) //nolint:gosec // G115: Getuid is a Unix uid and fits uint32.
}
