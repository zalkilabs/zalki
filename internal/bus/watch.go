package bus

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// watchTTL is how long a one-shot completion watch stays armed.
const watchTTL = 12 * time.Hour

// statusLineLimit is the maximum status text copied from a Stop hook.
const statusLineLimit = 200

// WatchResult is the watch_agent tool result. A watching result arms one
// notice. An ended result answers a session that has already exited or retired.
type WatchResult struct {
	Status    string `json:"status"`
	To        string `json:"to"`
	Event     string `json:"event,omitempty"`
	At        string `json:"at,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// Watch is one pending notice from Watcher to Target.
type Watch struct {
	Schema    int    `json:"schema"`
	Watcher   string `json:"watcher"`
	Target    string `json:"target"`
	CreatedAt string `json:"created_at,omitempty"`
	ExpiresAt string `json:"expires_at"`
}

// Watch records or refreshes one completion notice for actor about to.
// A retired or exited target is answered immediately and stores nothing.
func (s *Service) Watch(actor, key, to string) (WatchResult, error) {
	var result WatchResult
	err := s.Store.locked(func() error {
		watcher, err := s.Store.authenticate(actor, key)
		if err != nil {
			return err
		}
		target, err := s.Store.resolve(to)
		if err != nil {
			return err
		}
		if watcher.ID == target.ID {
			return model.NewError(model.CodeInvalidInput, "watching your own session is not supported")
		}
		result.To = target.ID
		if target.Retired || s.Store.sessionLiveness(target) == model.LivenessExited {
			result.Status = "ended"
			result.Event = "ended"
			result.At = target.UpdatedAt
			if result.At == "" {
				result.At = model.Timestamp()
			}
			return nil
		}
		now := time.Now().UTC()
		expires := now.Add(watchTTL).Format(time.RFC3339Nano)
		if err := s.Store.saveWatch(Watch{Schema: recordSchema, Watcher: watcher.ID, Target: target.ID, CreatedAt: now.Format(time.RFC3339Nano), ExpiresAt: expires}); err != nil {
			return err
		}
		result.Status = "watching"
		result.ExpiresAt = expires
		return nil
	})
	return result, err
}

func (s Store) watchPath(watcher, target string) (string, error) {
	if _, err := s.sessionPath(watcher); err != nil {
		return "", err
	}
	if _, err := s.sessionPath(target); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, "watches", strings.ReplaceAll(target, ":", "_"), strings.ReplaceAll(watcher, ":", "_")+".json"), nil
}

func (s Store) saveWatch(v Watch) error {
	path, err := s.watchPath(v.Watcher, v.Target)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	v.Schema = recordSchema
	return s.writeRecord(path, v)
}

// consumeWatches removes due watches on target. A watch created after asOf stays
// armed so a Stop already in progress cannot consume a subscription to the next turn.
// Expired watches are removed and not returned.
func (s Store) consumeWatches(target string, asOf time.Time) ([]Watch, error) {
	var due []Watch
	err := s.locked(func() (err error) {
		due, err = s.consumeWatchesLocked(target, asOf)
		return err
	})
	return due, err
}

// consumeWatchesLocked is consumeWatches for a caller already holding the journal lock.
func (s Store) consumeWatchesLocked(target string, asOf time.Time) ([]Watch, error) {
	var due []Watch
	if _, err := s.sessionPath(target); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.dir, "watches", strings.ReplaceAll(target, ":", "_"))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		watch, consumed, err := consumeWatchFile(path, target, asOf, now)
		if err != nil {
			return nil, err
		}
		if consumed {
			due = append(due, watch)
		}
	}
	return due, nil
}

func consumeWatchFile(path, target string, asOf, now time.Time) (Watch, bool, error) {
	var watch Watch
	if err := readRecord(path, &watch, &watch.Schema); err != nil {
		return Watch{}, false, err
	}

	expires, err := time.Parse(time.RFC3339Nano, watch.ExpiresAt)
	if err != nil || !expires.After(now) || watch.Target != target {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return Watch{}, false, removeErr
		}
		return Watch{}, false, nil
	}
	if watch.CreatedAt != "" {
		created, createdErr := time.Parse(time.RFC3339Nano, watch.CreatedAt)
		if createdErr == nil && created.After(asOf) {
			return Watch{}, false, nil
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Watch{}, false, err
	}
	return watch, true, nil
}

func completionKind(event agent.HookInput, life agent.Lifecycle) (string, bool) {
	switch event.Event {
	case "SessionEnd":
		// A kept session is only unloaded: it stays listed, so it has not ended.
		return "ended", !life.KeepOnSessionEnd
	case "Stop":
		return "idle", true
	default:
		return "", false
	}
}

func statusLine(text string) string {
	if strings.ContainsRune(text, 0) {
		return ""
	}
	text = strings.Join(strings.Fields(text), " ")
	if text == "" || len(text) <= statusLineLimit {
		return text
	}
	const ellipsis = "…"
	budget := statusLineLimit - len(ellipsis)
	cut := budget
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	if space := strings.LastIndexByte(text[:cut], ' '); space >= budget/2 {
		cut = space
	}
	return text[:cut] + ellipsis
}

func completionBody(subject model.Session, event, at, line string) string {
	name := model.QuoteDisplayName(subject.Name)
	verb := "finished a turn"
	if event == "ended" {
		verb = "ended the session"
	}
	body := fmt.Sprintf("Zalki notice: %s (%s) %s at %s", name, subject.ID, verb, at)
	if line != "" {
		body += "\n" + line
	}
	return body
}

func (s *Service) notifyWatches(ctx context.Context, actor string, event agent.HookInput, life agent.Lifecycle, asOf time.Time, fences ...sessionFence) error {
	kind, ok := completionKind(event, life)
	if !ok {
		return nil
	}
	watches, err := consumeHookWatches(s.Store, actor, asOf, fences...)
	if err != nil || len(watches) == 0 {
		return err
	}
	var subject model.Session
	err = s.Store.readLocked(func() error {
		var err error
		subject, err = sessionUnderFence(s.Store, actor, fences...)
		return err
	})
	if err != nil {
		return err
	}
	body := completionBody(subject, kind, model.Timestamp(), statusLine(event.LastAssistantMessage))
	var first error
	for _, watch := range watches {
		if _, err := s.deliverCompletion(ctx, watch.Watcher, subject, body); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *Service) deliverCompletion(ctx context.Context, watcherID string, subject model.Session, body string) (model.Message, error) {
	var msg model.Message
	var target model.Session
	var fresh bool
	err := s.Store.locked(func() error {
		current, err := s.Store.session(watcherID)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		target = current
		at := model.Timestamp()
		msg = model.Message{
			Schema: recordSchema, ID: newID(), Kind: model.NoticeKind, From: subject.ID, FromName: subject.Name,
			FromLabel: "Zalki", To: current.ID, Body: body,
			TargetGeneration: current.Generation, CreatedAt: at, Status: model.StatusAttempting, History: model.OpenHistory(at),
		}
		if current.State == model.StateApproval {
			if err := approvals(s.Store).holdForApproval(&msg); err != nil {
				if moveErr := msg.SettleNotSent(model.ErrorCodeOf(err), err.Error()); moveErr != nil {
					return moveErr
				}
			}
		} else {
			fresh = true
		}
		return approvals(s.Store).saveReservation(msg)
	})
	if err != nil || !fresh || msg.ID == "" {
		return msg, err
	}
	return s.deliverReserved(ctx, msg, target)
}

// NoticeDeliveryError reports best-effort notice failures separately from
// journal observation errors. CLI diagnostics can warn without hiding results.
type NoticeDeliveryError struct{ Err error }

func (e *NoticeDeliveryError) Error() string {
	return "completion notice delivery failed: " + e.Err.Error()
}
func (e *NoticeDeliveryError) Unwrap() error { return e.Err }

// NoticeExitedSessions delivers an ended notice for each unexpired watch whose
// target is retired or has positive exit evidence. List and prune call it
// when they observe that exit. An expired watch is removed and not delivered.
func (s *Service) NoticeExitedSessions(ctx context.Context) error {
	var exited []model.Session
	err := s.Store.locked(func() error {
		sessions, err := s.Store.rawSessions()
		if err != nil {
			return err
		}
		for _, v := range sessions {
			if !v.Retired && s.Store.sessionLiveness(v) != model.LivenessExited {
				continue
			}
			exited = append(exited, v)
		}
		return nil
	})
	if err != nil {
		return err
	}
	var first error
	for _, subject := range exited {
		watches, err := s.Store.consumeWatches(subject.ID, time.Now())
		if err != nil {
			return err
		}
		if err := s.deliverEnded(ctx, subject, watches); err != nil && first == nil {
			first = err
		}
	}
	if first != nil {
		return &NoticeDeliveryError{Err: first}
	}
	return nil
}

// deliverEnded sends the ended notice for subject to each consumed watch and
// returns the first delivery failure.
func (s *Service) deliverEnded(ctx context.Context, subject model.Session, watches []Watch) error {
	var first error
	body := completionBody(subject, "ended", model.Timestamp(), "")
	for _, watch := range watches {
		message, err := s.deliverCompletion(ctx, watch.Watcher, subject, body)
		if err == nil && message.Receipt != nil && message.Receipt.Error != "" && !message.IsQueuedForApproval() {
			err = model.NewError(model.CodeUnavailable, "completion notice was not delivered")
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

func consumeHookWatches(s Store, actor string, asOf time.Time, fences ...sessionFence) ([]Watch, error) {
	if len(fences) == 0 {
		return s.consumeWatches(actor, asOf)
	}
	var due []Watch
	err := s.locked(func() error {
		if _, err := sessionUnderFence(s, actor, fences...); err != nil {
			return err
		}
		var err error
		due, err = s.consumeWatchesLocked(actor, asOf)
		return err
	})
	return due, err
}
