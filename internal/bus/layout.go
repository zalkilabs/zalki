package bus

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/zalkilabs/zalki/internal/fsutil"
)

const (
	sessionsDir = "sessions"
	messagesDir = "messages"
)

// stateFolders are the folders Zalki keeps in its state folder, a parent before its child. The
// doctor checks each one. A new folder goes here: a test reads the sources and fails without it.
var stateFolders = []string{
	sessionsDir, messagesDir, openMessagesDir, unreadMessagesDir, "transactions", "transactions/grok-admission-v1", "commits", "events", "events/records",
	"runtimes", "watches", "flood", "wakes", callsDir, ownerRecordsDir, listenOffersDir, offeredDir, listenerCyclesDir,
	"admission", "admission/grok-v1", foreignDir, "plugins", "logs", namesDir, replacementsDir,
}

// unusableStateFolders names the state folders that are there but are not a folder of the user
// that only the user can open, or that the user cannot read, write and open. A refused state folder
// has its own message, so nothing inside it is judged. Nothing on disk is changed.
func unusableStateFolders(state string) []string {
	if fsutil.CheckPrivateDir(state) != nil {
		return nil
	}
	var unusable []string
	for _, name := range stateFolders {
		if !slices.Contains(unusable, path.Dir(name)) && !usableFolder(filepath.Join(state, name)) {
			unusable = append(unusable, name)
		}
	}
	return unusable
}

// usableFolder is true for a missing path too: Zalki makes the folder when it needs it.
func usableFolder(folder string) bool {
	info, err := os.Lstat(folder)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return fsutil.CheckPrivateDir(folder) == nil && info.Mode().Perm()&0o700 == 0o700
}
