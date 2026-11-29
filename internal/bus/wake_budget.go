package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// A wake is a message that reaches an idle chat and so starts a turn of its
// model. Two agents that answer each other can keep each other awake for
// hours, so a chat may be woken only so often in one hour: by one sender, and
// by all senders. The flood limits count every message; these count only wakes.

// wakeHeldOutput is kept in the receipt of a message that a wake limit held
// back, so the chat that finally gets it can be told why it came late.
const wakeHeldOutput = "held by a wake limit"

// heldClause is the short clause printed before a message that a wake limit
// held back, or "" for any other message. It says how long the message waited.
func heldClause(msg model.Message, now time.Time) string {
	if msg.Receipt == nil || msg.Receipt.Status != model.StatusPendingActivity || msg.Receipt.Output != wakeHeldOutput {
		return ""
	}
	at, err := time.Parse(time.RFC3339Nano, msg.Receipt.At)
	if err != nil {
		return "(held: wake limit)"
	}
	minutes := int(now.Sub(at) / time.Minute)
	switch {
	case minutes < 1:
		return "(held under 1 min: wake limit)"
	case minutes < 60:
		return fmt.Sprintf("(held %d min: wake limit)", minutes)
	case minutes%60 == 0:
		return fmt.Sprintf("(held %d h: wake limit)", minutes/60)
	}
	return fmt.Sprintf("(held %d h %d min: wake limit)", minutes/60, minutes%60)
}

// wakeWindow is the rolling time the wake limits count over.
const wakeWindow = time.Hour

// WithWakeLimits sets how many wakes of one idle chat are allowed in an hour:
// from one sender, and from all senders. Zero turns a limit off. A Store built
// without this option has no wake limits.
func WithWakeLimits(perPair, perReceiver int) StoreOption {
	return func(s *Store) { s.wakePerPair, s.wakePerReceiver = perPair, perReceiver }
}

// wakeRecord holds the wake times, in Unix milliseconds, of one receiver within
// the last hour. Senders are keyed by a derived ID, never by their address.
type wakeRecord struct {
	Target  string             `json:"target"`
	Inbound []int64            `json:"inbound,omitempty"`
	Senders map[string][]int64 `json:"senders,omitempty"`
}

// wakeVerdict says whether a wake is within the limits. When it is not, Count
// wakes already happened in the window, and Limit is the limit that was reached.
type wakeVerdict struct {
	Over     bool
	Receiver bool
	Count    int
	Limit    int
}

func wakeLimited(s Store) bool { return s.wakePerPair > 0 || s.wakePerReceiver > 0 }

func wakePath(s Store, target string) (string, error) {
	if _, err := s.sessionPath(target); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, "wakes", strings.ReplaceAll(target, ":", "_")+".json"), nil
}

// spendWake counts one wake of an idle receiver and says whether it is allowed.
// A wake over a limit is not counted. A record that cannot be read or written
// never stops a message: the wake is allowed and the failure is logged.
func spendWake(s Store, msg model.Message, now time.Time) wakeVerdict {
	var verdict wakeVerdict
	if !wakeLimited(s) || msg.Kind == model.NoticeKind {
		return verdict
	}
	err := s.locked(func() error {
		var err error
		verdict, err = spendWakeLocked(s, msg, now)
		return err
	})
	if err != nil {
		s.logEvent(slog.LevelWarn, "wake.budget_unavailable", eventData{MessageID: msg.ID, Err: err})
		return wakeVerdict{}
	}
	return verdict
}

func spendWakeLocked(s Store, msg model.Message, now time.Time) (wakeVerdict, error) {
	path, err := wakePath(s, msg.To)
	if err != nil {
		return wakeVerdict{}, err
	}
	record := loadWakes(s, path, msg.To, now)
	sender := derivedID("zalki/wake/sender/v1", msg.From)
	pair := record.Senders[sender]
	if s.wakePerPair > 0 && len(pair) >= s.wakePerPair {
		return wakeVerdict{Over: true, Count: len(pair), Limit: s.wakePerPair}, nil
	}
	if s.wakePerReceiver > 0 && len(record.Inbound) >= s.wakePerReceiver {
		return wakeVerdict{Over: true, Receiver: true, Count: len(record.Inbound), Limit: s.wakePerReceiver}, nil
	}
	at := now.UnixMilli()
	if s.wakePerPair > 0 {
		record.Senders[sender] = append(pair, at)
	}
	if s.wakePerReceiver > 0 {
		record.Inbound = append(record.Inbound, at)
	}
	return wakeVerdict{}, saveWakes(path, record)
}

// loadWakes returns the wake times of the target that are still in the window,
// for the limits that are on. A missing or unusable file counts as no wakes.
func loadWakes(s Store, path, target string, now time.Time) wakeRecord {
	var record wakeRecord
	if err := statefile.ReadJSON(path, maxStateFileBytes, &record); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.logEvent(slog.LevelWarn, "wake.budget_reset", eventData{Err: err})
		record = wakeRecord{}
	}
	if record.Target != target {
		record = wakeRecord{Target: target}
	}
	cutoff := now.Add(-wakeWindow).UnixMilli()
	fresh := wakeRecord{Target: target, Senders: map[string][]int64{}}
	if s.wakePerReceiver > 0 {
		fresh.Inbound = recentWakes(record.Inbound, cutoff)
	}
	if s.wakePerPair > 0 {
		for sender, times := range record.Senders {
			if kept := recentWakes(times, cutoff); len(kept) > 0 {
				fresh.Senders[sender] = kept
			}
		}
	}
	return fresh
}

func recentWakes(times []int64, cutoff int64) []int64 {
	var kept []int64
	for _, at := range times {
		if at > cutoff {
			kept = append(kept, at)
		}
	}
	return kept
}

func saveWakes(path string, record wakeRecord) error {
	if err := privateDir(filepath.Dir(path)); err != nil {
		return err
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, append(encoded, '\n'))
}

// wakeNote is the sentence for the sender of a message that was over a wake
// limit. A chat that reads its messages from hooks gets the message later; for
// any other chat the message was delivered anyway.
func wakeNote(verdict wakeVerdict, deferred bool) string {
	who := "you have woken this chat"
	if verdict.Receiver {
		who = "this chat was woken"
	}
	times := fmt.Sprintf("%d times", verdict.Count)
	if verdict.Count == 1 {
		times = "once"
	}
	count := fmt.Sprintf("%s in the last hour (the limit is %d)", times, verdict.Limit)
	if deferred {
		return fmt.Sprintf("Stored without waking: %s %s. It gets the message when it next runs.", who, count)
	}
	return fmt.Sprintf("Delivered, but %s %s. If you and this chat keep answering each other, stop.", who, count)
}
