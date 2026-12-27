package bus

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

// Unread markers let an inbox read open only the messages that still wait for
// their receiver, instead of every message file. Each receiver has a folder,
// named like its session file, with one empty file per message ID. Message
// files are never deleted or moved for this.
//
// Rule: under the journal lock, every unread message
//   - has a marker that is durable, in a folder whose name is durable, or
//   - has an event after the unread position (see unread_position.go), or
//   - the position is not valid, and the inbox read scans every message file.
//
// Who writes what:
//   - Saving a message record makes no marker. The event that is committed with
//     the record covers it. After it wrote a record that is not unread, the save
//     removes the marker of that record.
//   - Markers are made only by writeUnreadMarkers, which then moves the position:
//     an inbox read that found many events after the position, an inbox read
//     that had to scan every file, and zalki prune.
//   - A reader removes a marker whose record is missing or not unread, after it
//     syncs messages/, as the open-message markers do.
//
// Not noticed until zalki prune or a full scan: a message file that was added,
// replaced or copied in by hand, and a marker or a receiver folder that was
// removed by hand. A removed unread/ folder and a replaced event journal are
// noticed.
const unreadMessagesDir = "unread"

// unreadableMarkersDir is a marker folder in unread/ for message files that a
// full scan could not read. Their receiver is not known, so every inbox read
// visits them. A marker stays there while its record is unreadable or unread.
const unreadableMarkersDir = "_unreadable"

// syncUnreadMarkers syncs a directory for the unread markers. Tests replace it
// to check when and what is synced.
var syncUnreadMarkers = fsutil.SyncDir

// readUnreadRecord reads the record of one candidate. Tests replace it to count
// the reads.
var readUnreadRecord = func(s Store, id string) (model.Message, error) { return s.message(id) }

// unreadMessage reports whether msg still waits for its receiver: it is not
// acknowledged and its status allows an acknowledgement.
func unreadMessage(msg model.Message) bool {
	return msg.AcknowledgedAt == "" && msg.Status.CanAcknowledge()
}

// unreadFolder is the marker folder of a receiver. Only a complete session
// address has one: no session can read the inbox of another address, and a
// plugin reads its own inbox another way.
func unreadFolder(s Store, receiver string) (string, bool) {
	if model.ValidateSessionAddress(receiver) != nil || model.IsPluginInboxAddress(receiver) {
		return "", false
	}
	return filepath.Join(s.dir, unreadMessagesDir, strings.ReplaceAll(receiver, ":", "_")), true
}

func unreadableFolder(s Store) string {
	return filepath.Join(s.dir, unreadMessagesDir, unreadableMarkersDir)
}

// checkMarkerFolder checks a marker folder before anything in it is trusted,
// read or removed: unread/ and dir must be private folders of this user and no
// links. It reports false, with no error, when one of them is missing.
func checkMarkerFolder(s Store, dir string) (bool, error) {
	for _, path := range []string{filepath.Join(s.dir, unreadMessagesDir), dir} {
		err := fsutil.CheckPrivateDir(path)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

// createMarkerFile makes an empty file if it is missing.
func createMarkerFile(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) //nolint:gosec // G304: path is a marker folder plus a canonical UUID.
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// dropUnreadMarker removes the marker of a record that is not unread, if there
// is one. A failure is only logged: the extra marker costs one exact read until
// a reader removes it.
func dropUnreadMarker(s Store, receiver, id string) {
	dir, ok := unreadFolder(s, receiver)
	if !ok || !markerName(id) {
		return
	}
	exists, err := checkMarkerFolder(s, dir)
	if err != nil {
		s.logEvent(slog.LevelWarn, "message.open_marker_failed", eventData{MessageID: id, Err: err})
	}
	if !exists {
		return
	}
	if err := os.Remove(filepath.Join(dir, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.logEvent(slog.LevelWarn, "message.open_marker_failed", eventData{MessageID: id, Err: err})
	}
}

// unreadMarkerNames lists the message IDs that have a marker in dir. A missing
// folder has none. A folder that is not private or is a link is an error.
func unreadMarkerNames(s Store, dir string) (map[string]bool, error) {
	if exists, err := checkMarkerFolder(s, dir); err != nil || !exists {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if markerName(entry.Name()) {
			names[entry.Name()] = true
		}
	}
	return names, nil
}

// dropStaleUnreadMarkers removes markers in dir whose records a read found
// missing or not unread. It first syncs messages/, once, so the records are
// durable before their markers can disappear. If that sync fails, or the
// folder is not a private folder, the markers stay.
func dropStaleUnreadMarkers(s Store, dir string, ids []string) {
	if len(ids) == 0 {
		return
	}
	if exists, err := checkMarkerFolder(s, dir); err != nil || !exists {
		s.logEvent(slog.LevelWarn, "message.open_marker_failed", eventData{MessageID: ids[0], Err: err})
		return
	}
	if err := syncUnreadMarkers(filepath.Join(s.dir, messagesDir)); err != nil {
		s.logEvent(slog.LevelWarn, "message.open_marker_failed", eventData{MessageID: ids[0], Err: err})
		return
	}
	for _, id := range ids {
		if err := os.Remove(filepath.Join(dir, id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.logEvent(slog.LevelWarn, "message.open_marker_failed", eventData{MessageID: id, Err: err})
		}
	}
}

// visitInboxMessages visits the messages one list_messages call may show. A
// history read visits every message file. An inbox read visits the caller's
// marked records and the records that events after the unread position name
// for the caller. Without a valid position it visits every file, and then
// writes the markers and the position from that same scan.
func visitInboxMessages(s Store, r messageRead, visit func(model.Message) error) (skippedMessages, error) {
	if r.history {
		return s.eachReadableMessage(visit)
	}
	own, hasInbox := unreadFolder(s, r.query.Actor)
	// The head is read before any record: the position that this read may
	// write covers no event that comes after this point.
	head, err := readEventHead(s)
	if err != nil || !hasInbox {
		s.logEvent(slog.LevelInfo, "unread.index_scan", eventData{Actor: r.query.Actor, Err: err})
		return s.eachReadableMessage(visit)
	}
	tail, events, err := validUnreadTail(s, head)
	var mine, shared map[string]bool
	if err == nil {
		// The markers are listed before any record is visited. The position and
		// the markers are trusted only if unread/, the caller's folder and the
		// folder of unreadable files are private folders, no links, and can be
		// listed. If not, the read scans every file.
		mine, shared, err = listUnreadMarkers(s, own)
	}
	if err != nil {
		s.logEvent(slog.LevelInfo, "unread.index_scan", eventData{Actor: r.query.Actor, Err: err})
		return scanUnreadMessages(s, head, s.eachMessage, visit)
	}
	skipped, marked, err := visitMarkedMessages(s, r.query.Actor, own, mine, shared, tail, visit)
	if err == nil && events > unreadCatchUpAfter(s) {
		catchUpUnreadMarkers(s, head, tail, marked)
	}
	return skipped, err
}

// validUnreadTail returns the message events after the unread position, or an
// error when the position does not let the caller trust the markers.
func validUnreadTail(s Store, head eventHead) ([]model.EventMessage, uint64, error) {
	position, err := readUnreadPosition(s)
	if err != nil {
		return nil, 0, err
	}
	if !headHolds(head, position) {
		return nil, 0, errUnreadPositionInvalid
	}
	return unreadTail(s, position, head)
}

// listUnreadMarkers lists the markers an inbox read starts from: those in the
// caller's folder own and those in the folder of unreadable files.
func listUnreadMarkers(s Store, own string) (map[string]bool, map[string]bool, error) {
	mine, err := unreadMarkerNames(s, own)
	if err != nil {
		return nil, nil, err
	}
	shared, err := unreadMarkerNames(s, unreadableFolder(s))
	if err != nil {
		return nil, nil, err
	}
	return mine, shared, nil
}

// visitMarkedMessages visits the unread records of receiver: those with a
// marker in mine, the markers of its folder own, those with a marker in shared,
// the markers of the folder of unreadable files, and those named by an event of
// tail for this receiver. Each record is read once and decides. An unreadable
// record is counted. A marker whose record is missing or not unread is removed.
// The second result says, for each record that was read, whether it needs a
// marker: it is unreadable or unread.
func visitMarkedMessages(s Store, receiver, own string, mine, shared map[string]bool, tail []model.EventMessage, visit func(model.Message) error) (skippedMessages, map[string]bool, error) {
	var skipped skippedMessages
	var staleMine, staleShared []string
	defer func() {
		dropStaleUnreadMarkers(s, own, staleMine)
		dropStaleUnreadMarkers(s, unreadableFolder(s), staleShared)
	}()
	candidates := unreadCandidates(receiver, mine, shared, tail)
	marked := make(map[string]bool, len(candidates))
	for _, id := range candidates {
		message, readErr := readUnreadRecord(s, id)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			skipped.add(id)
			marked[id] = true
			continue
		}
		waits := readErr == nil && unreadMessage(message)
		marked[id] = waits
		shown := waits && message.To == receiver
		if mine[id] && !shown {
			staleMine = append(staleMine, id)
		}
		// A marker in the shared folder stays while its record is unread, also
		// when the record is for another receiver.
		if shared[id] && !waits {
			staleShared = append(staleShared, id)
		}
		if !shown {
			continue
		}
		if err := visit(message); err != nil {
			return skipped, nil, err
		}
	}
	return skipped, marked, nil
}

// unreadCandidates lists, in order and each once, the message IDs an inbox read
// of receiver must check: its own markers, the shared markers of unreadable
// files, and the messages that an event of tail names for it.
func unreadCandidates(receiver string, mine, shared map[string]bool, tail []model.EventMessage) []string {
	seen := make(map[string]bool, len(mine)+len(shared))
	for id := range mine {
		seen[id] = true
	}
	for id := range shared {
		seen[id] = true
	}
	for _, event := range tail {
		if event.To == receiver && markerName(event.ID) {
			seen[event.ID] = true
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// catchUpUnreadMarkers makes the markers for the unread records that the events
// of tail name, for every receiver, and moves the unread position to head. A
// record that cannot be read gets a marker from the receiver of its event; a
// record that is missing needs none. marked holds the answer for the records
// that this read already opened, so each record is read once.
func catchUpUnreadMarkers(s Store, head eventHead, tail []model.EventMessage, marked map[string]bool) {
	marks := map[string][]string{}
	seen := make(map[string]bool, len(tail))
	for _, event := range tail {
		dir, ok := unreadFolder(s, event.To)
		if !ok || seen[event.ID] {
			continue
		}
		seen[event.ID] = true
		if !markerName(event.ID) {
			s.logEvent(slog.LevelWarn, "unread.index_not_stamped", eventData{MessageID: event.ID, Err: errUnreadMarkerName})
			return
		}
		needs, known := marked[event.ID]
		if !known {
			message, err := readUnreadRecord(s, event.ID)
			needs = !errors.Is(err, os.ErrNotExist) && (err != nil || unreadMessage(message))
		}
		if needs {
			marks[dir] = append(marks[dir], event.ID)
		}
	}
	writeUnreadMarkers(s, head, marks)
}

// scanUnreadMessages reads every message file through each, passes the
// readable ones to visit if it is set, and then writes the markers and the
// unread position from that scan. An unreadable file is counted and gets a
// marker in the folder of unreadable files, so it does not stop the position;
// a file whose name is no message ID can hold no message and gets none.
func scanUnreadMessages(s Store, head eventHead, each messageIterator, visit func(model.Message) error) (skippedMessages, error) {
	var skipped skippedMessages
	marks := map[string][]string{}
	unnamed := ""
	err := each(func(id string, message model.Message, readErr error) error {
		if readErr != nil {
			skipped.add(id)
			if markerName(id) {
				marks[unreadableFolder(s)] = append(marks[unreadableFolder(s)], id)
			}
			return nil
		}
		if dir, ok := unreadFolder(s, message.To); ok && unreadMessage(message) {
			if markerName(id) {
				marks[dir] = append(marks[dir], id)
			} else {
				unnamed = id
			}
		}
		if visit == nil {
			return nil
		}
		return visit(message)
	})
	switch {
	case err != nil:
	case unnamed != "":
		s.logEvent(slog.LevelWarn, "unread.index_not_stamped", eventData{MessageID: unnamed, Err: errUnreadMarkerName})
	default:
		writeUnreadMarkers(s, head, marks)
	}
	return skipped, err
}

// writeUnreadMarkers is the only writer of markers and of the unread position.
// marks holds, for each marker folder, the message IDs that must have a marker.
// head is the journal range that was read before the records behind marks.
//
// Order: add the missing markers; sync every folder of marks, so that markers
// which were there before are durable too; sync unread/ and the state folder,
// always, so that the folder names are durable; then write the position. If a
// step fails, the position does not move and a warning says why.
func writeUnreadMarkers(s Store, head eventHead, marks map[string][]string) {
	if id, err := addUnreadMarkers(s, head, marks); err != nil {
		s.logEvent(slog.LevelWarn, "unread.index_not_stamped", eventData{MessageID: id, Err: err})
	}
}

func addUnreadMarkers(s Store, head eventHead, marks map[string][]string) (string, error) {
	root := filepath.Join(s.dir, unreadMessagesDir)
	if err := privateDir(root); err != nil {
		return "", err
	}
	for dir, ids := range marks {
		if err := privateDir(dir); err != nil {
			return ids[0], err
		}
		for _, id := range ids {
			if err := createMarkerFile(filepath.Join(dir, id)); err != nil {
				return id, err
			}
		}
		if err := syncUnreadMarkers(dir); err != nil {
			return ids[0], err
		}
	}
	if err := syncUnreadMarkers(root); err != nil {
		return "", err
	}
	if err := syncUnreadMarkers(s.dir); err != nil {
		return "", err
	}
	// The position holds the head from before the records were read. Events
	// that this lock hold added since then stay after the position.
	now, err := readEventHead(s)
	if err != nil {
		return "", err
	}
	if now.epoch != head.epoch || now.last < head.last {
		return "", errUnreadJournalChanged
	}
	return "", writeUnreadPosition(s, unreadPosition{Epoch: head.epoch, Sequence: head.last})
}

// repairUnreadMarkers writes the unread markers and the position from one full
// scan for zalki prune. The caller holds the journal lock.
func repairUnreadMarkers(s Store, each messageIterator) error {
	removeUnreadPositionTemps(s)
	head, err := readEventHead(s)
	if err != nil {
		return err
	}
	_, err = scanUnreadMessages(s, head, each, nil)
	return err
}
