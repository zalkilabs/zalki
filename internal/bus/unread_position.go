package bus

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// The unread position says up to which event of the event journal the unread
// markers are complete. A message file and its event are written in one
// durable commit, by every program that writes message files, so each change
// that can make a message unread has an event. An inbox read therefore needs
// the markers and the events after the position, not every message file.
//
// The position is written only after the markers it covers, their folders and
// the folder names are durable (see writeUnreadMarkers). The file itself is not
// synced: after a crash it is missing, older or damaged. An older position
// only means more events to read; the other two mean a full scan.
//
// The file is inside unread/, so a marker folder that was removed or replaced
// has no position.
const (
	unreadPositionFile = "position.json"
	unreadPositionTemp = ".position-*.tmp"
	maxUnreadPosition  = 256
)

// unreadCatchUpLimit is the most events an inbox read leaves after the
// position. With more, the read writes the missing markers and moves the
// position. Tests lower it.
var unreadCatchUpLimit uint64 = 256

var (
	errUnreadPositionInvalid = errors.New("unread position is missing or not valid")
	errUnreadJournalChanged  = errors.New("event journal was replaced")
	errUnreadMarkerName      = errors.New("message ID cannot name a marker")
)

// unreadPosition is the content of the position file. An empty epoch with
// sequence 0 stands for a journal that has no event.
type unreadPosition struct {
	Epoch    string `json:"epoch"`
	Sequence uint64 `json:"sequence,string"`
}

// eventHead is the range of events the journal holds now. The zero value is a
// journal without events.
type eventHead struct {
	epoch       string
	first, last uint64
}

// readEventHead reads the range of the event journal. A journal without a
// metadata file has no events; the epoch that readMetadata makes up for it is
// not used.
func readEventHead(s Store) (eventHead, error) {
	metadata, raw, err := (commitWriter{dir: s.dir}).readMetadata()
	if err != nil || raw == nil {
		return eventHead{}, err
	}
	return eventHead{epoch: metadata.Epoch, first: metadata.First, last: metadata.Last}, nil
}

// headHolds reports whether every event after position p is still in the journal.
func headHolds(h eventHead, p unreadPosition) bool {
	if h.epoch == "" {
		return p == unreadPosition{}
	}
	return p.Epoch == h.epoch && p.Sequence >= h.first-1 && p.Sequence <= h.last
}

// readUnreadPosition reads the position file. Every failure, also a file that
// a crash left empty, is errUnreadPositionInvalid or a read error. The read
// refuses a link only as the file itself, so unread/ is checked first: the
// file is not read through a folder that is a link or not private.
func readUnreadPosition(s Store) (unreadPosition, error) {
	root := filepath.Join(s.dir, unreadMessagesDir)
	if err := fsutil.CheckPrivateDir(root); err != nil {
		return unreadPosition{}, err
	}
	raw, err := statefile.ReadBytes(filepath.Join(root, unreadPositionFile), maxUnreadPosition)
	if err != nil {
		return unreadPosition{}, err
	}
	// Both fields must be in the file: an empty object is no position.
	var file struct {
		Epoch    *string `json:"epoch"`
		Sequence *uint64 `json:"sequence,string"`
	}
	if err := statefile.DecodeStrictRecordJSON(raw, &file); err != nil || file.Epoch == nil || file.Sequence == nil {
		return unreadPosition{}, errUnreadPositionInvalid
	}
	p := unreadPosition{Epoch: *file.Epoch, Sequence: *file.Sequence}
	if (p.Epoch == "" && p.Sequence != 0) || (p.Epoch != "" && !canonicalEventID(p.Epoch)) {
		return unreadPosition{}, errUnreadPositionInvalid
	}
	return p, nil
}

// writeUnreadPosition replaces the position file. It is not synced.
func writeUnreadPosition(s Store, p unreadPosition) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	root := filepath.Join(s.dir, unreadMessagesDir)
	temp, err := os.CreateTemp(root, unreadPositionTemp)
	if err != nil {
		return err
	}
	_, err = temp.Write(raw)
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp.Name(), filepath.Join(root, unreadPositionFile))
	}
	if err != nil {
		_ = os.Remove(temp.Name())
	}
	return err
}

// removeUnreadPositionTemps removes temporary position files that a crash left.
// It removes nothing through an unread/ that is not a private folder.
func removeUnreadPositionTemps(s Store) {
	root := filepath.Join(s.dir, unreadMessagesDir)
	if exists, err := checkMarkerFolder(s, root); err != nil || !exists {
		if err != nil {
			s.logEvent(slog.LevelWarn, "unread.index_not_stamped", eventData{Err: err})
		}
		return
	}
	leftovers, _ := filepath.Glob(filepath.Join(s.dir, unreadMessagesDir, unreadPositionTemp))
	for _, path := range leftovers {
		_ = os.Remove(path)
	}
}

// readUnreadEvent reads one event of the tail. Tests replace it to count the
// reads.
var readUnreadEvent = readEventAt

// unreadTail reads the events after position p up to head. It returns the
// message events in journal order and the number of events it read. An event
// that cannot be read is an error: the caller then scans every message file.
func unreadTail(s Store, p unreadPosition, head eventHead) (messages []model.EventMessage, events uint64, err error) {
	for sequence := p.Sequence; sequence < head.last; {
		sequence++
		event, err := readUnreadEvent(s, head.epoch, sequence)
		if err != nil {
			return nil, 0, err
		}
		if event.Message != nil {
			messages = append(messages, *event.Message)
		}
	}
	return messages, head.last - p.Sequence, nil
}

// unreadCatchUpAfter is the tail length above which an inbox read moves the
// position: unreadCatchUpLimit, and never more than a quarter of the events the
// journal keeps.
func unreadCatchUpAfter(s Store) uint64 {
	return max(1, min(unreadCatchUpLimit, (commitWriter{dir: s.dir}).eventLimit()/4))
}
