package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// preparePruneMessages captures one file list for both scans under the journal
// lock. A partial or failed listing cannot be used to repair the marker index.
func preparePruneMessages(r *pruneRun) error {
	dir := filepath.Join(r.store.dir, "messages")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	r.messages = func(visit func(string, model.Message, error) error) error {
		return scanPruneMessages(r, dir, entries, visit)
	}
	if r.dryRun {
		return nil
	}
	if err := markers(r.store).repair(r.messages); err != nil {
		return err
	}
	return repairUnreadMarkers(r.store, r.messages)
}

func scanPruneMessages(r *pruneRun, dir string, entries []os.DirEntry, visit func(string, model.Message, error) error) error {
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		msg, err := readMessageFile(filepath.Join(dir, entry.Name()), id)
		if err == nil && !model.IsCanonicalUUID(id) {
			err = model.NewError(model.CodeInvalidIdentity, "message file name is not a canonical UUID")
		}
		if err != nil && r.messageReadErr == nil && !permanentPruneMessageError(err) {
			r.messageReadErr = fmt.Errorf("prune could not read all messages: %w", err)
		}
		if err := visit(id, msg, err); err != nil {
			return err
		}
	}
	return nil
}

// A recorded format or identity refusal stays permanent. Treat unfamiliar
// errors as incomplete reads so expiry cannot discard the generation evidence.
func permanentPruneMessageError(err error) bool {
	if errors.Is(err, statefile.ErrInvalidFile) || errors.Is(err, statefile.ErrInvalidData) {
		return true
	}
	code := model.ErrorCodeOf(err)
	if code == model.CodeUnsupportedSchema || code == model.CodeInvalidIdentity {
		return true
	}
	var malformed *json.SyntaxError
	var wrongType *json.UnmarshalTypeError
	return errors.As(err, &malformed) || errors.As(err, &wrongType)
}

// settleRegisteredMessages runs after the new registration has been saved. An
// interrupted settlement can be retried by prune using the committed generation.
func settleRegisteredMessages(s Store, current model.Session, preserved bool) {
	if preserved {
		return
	}
	_, err := markers(s).eachReadable(func(msg model.Message) error {
		if msg.To == current.ID && isFromEarlierGeneration(msg, current.Generation) {
			return settleEarlierMessage(s, msg)
		}
		return nil
	})
	if err != nil {
		s.logEvent(slog.LevelWarn, "message.replacement_settlement_failed", eventData{
			Actor: current.ID, Agent: current.Kind, Generation: current.Generation, Err: err,
		})
	}
}

// settleWaitingMessages uses the session snapshot taken before retention can
// remove a record. Its generation is enough to prove a replacement.
func settleWaitingMessages(r *pruneRun, sessions []model.Session) error {
	generations := make(map[string]string, len(sessions))
	for _, record := range sessions {
		generations[record.ID] = record.Generation
	}
	// Prune has already repaired the marker index. Read the journal without
	// retrying any failed marker cleanup during this run.
	_, err := visitReadableMessages(r.messages, func(msg model.Message) error {
		if r.dryRun {
			return nil
		}
		if isFromEarlierGeneration(msg, generations[msg.To]) {
			return settleEarlierMessage(r.store, msg)
		}
		_, err := settleUnconfirmed(r.store, msg, r.now)
		return err
	})
	return err
}

func settleEarlierMessage(s Store, msg model.Message) error {
	if err := msg.SettleReplaced(); err != nil {
		return err
	}
	return s.saveMessage(fitRecord(msg))
}

func isFromEarlierGeneration(msg model.Message, current string) bool {
	return msg.WaitsForHook() && msg.TargetGeneration != current &&
		model.IsCanonicalUUID(msg.TargetGeneration) && model.IsCanonicalUUID(current)
}

func isChatAddress(address string) bool {
	return model.ValidateSessionAddress(address) == nil && !model.IsPluginInboxAddress(address)
}

// fitRecord keeps the original and latest history entries when there is room.
// For older records near the size limit it favors the latest entry.
func fitRecord(msg model.Message) model.Message {
	for len(msg.History) != 0 {
		if _, err := encodeStateJSON(msg); err == nil {
			break
		}
		if len(msg.History) <= 2 {
			msg.History = msg.History[1:]
		} else {
			msg.History = append(append([]model.HistoryEntry{}, msg.History[0]), msg.History[2:]...)
		}
	}
	return msg
}

// countWaitingMessages observes the journal directly so doctor leaves the open
// message markers alone. Missing or unreadable chats cannot prove replacement.
func countWaitingMessages(s Store, sessions []model.Session) (WaitingMessageCounts, error) {
	records := make(map[string]model.Session, len(sessions))
	for _, record := range sessions {
		records[record.ID] = record
	}
	var counts WaitingMessageCounts
	_, err := s.eachReadableMessage(func(msg model.Message) error {
		if !msg.WaitsForHook() || !isChatAddress(msg.To) || !model.IsCanonicalUUID(msg.TargetGeneration) {
			return nil
		}
		record := records[msg.To]
		switch {
		case msg.TargetGeneration == record.Generation && record.Retired:
			counts.Closed++
		case isFromEarlierGeneration(msg, record.Generation):
			counts.Earlier++
		}
		return nil
	})
	return counts, err
}
