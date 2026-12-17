package bus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// watchTTL is how long a one-shot completion watch stays armed by default.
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
		expires := now.Add(cmp.Or(s.Store.watchLife, watchTTL)).Format(time.RFC3339Nano)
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
	return filepath.Join(s.dir, "watches", watchDirName(target), watchDirName(watcher)+".json"), nil
}

// watchDirName is the file name of a session in the watches folder.
func watchDirName(id string) string { return strings.ReplaceAll(id, ":", "_") }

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

// claimFunc is called for each due watch, with the journal lock held, before
// the watch file is removed. A claim error keeps the watch. The optional
// callback runs after successful removal.
type claimFunc func(Watch) (removed func(), err error)

// consumeWatches claims and removes due watches on target. A watch created after
// asOf stays armed so a Stop already in progress cannot consume a subscription to
// the next turn. Expired watches are removed and not claimed. The returned
// watches are the ones that were claimed and removed; they come back together
// with the first error, so the caller can still deliver what was claimed.
func (s Store) consumeWatches(target string, asOf time.Time, claim claimFunc) ([]Watch, error) {
	var due []Watch
	err := s.locked(func() (err error) {
		due, err = s.consumeWatchesLocked(target, asOf, claim)
		return err
	})
	return due, err
}

// consumeWatchesLocked is consumeWatches for a caller already holding the journal lock.
// A watch is removed only after claim saved its notice. The callback for
// immediate delivery runs only after removal. Approval can release an already
// held notice independently. A failed claim or removal keeps the watch for a
// retry, and the other watches are still handled.
func (s Store) consumeWatchesLocked(target string, asOf time.Time, claim claimFunc) ([]Watch, error) {
	var due []Watch
	if _, err := s.sessionPath(target); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.dir, "watches", watchDirName(target))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var first error
	now := time.Now()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		watch, isDue, err := readDueWatch(path, target, asOf, now)
		if err != nil {
			return due, errors.Join(first, err)
		}
		if !isDue {
			continue
		}
		removed, err := claim(watch)
		if err != nil {
			first = errors.Join(first, err)
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			first = errors.Join(first, err)
			continue
		}
		if removed != nil {
			removed()
		}
		due = append(due, watch)
	}
	return due, first
}

// readDueWatch reads one watch file. It removes a file that is expired or names
// another target, and keeps one that is created after asOf. A due watch stays in place.
func readDueWatch(path, target string, asOf, now time.Time) (Watch, bool, error) {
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

func completionBody(subject model.Session, event, line string) string {
	name := model.QuoteDisplayName(subject.Name)
	verb := "finished a turn"
	switch event {
	case "ended":
		verb = "ended the session"
	case "failed":
		verb = "ended a turn with an error"
	}
	body := fmt.Sprintf("Zalki notice: %s (%s) %s", name, subject.ID, verb)
	if line != "" {
		body += "\n" + line
	}
	return body
}

// reservedNotice is a notice that is saved in the journal and not yet delivered.
type reservedNotice struct {
	msg    model.Message
	target model.Session
}

// noticeID reserves one server-derived message ID per armed watch. A Stop
// and an exit can both retry the same watch and must find the first notice.
func noticeID(watch Watch) string {
	return derivedID("zalki/watch-notice/v1", watch.Watcher, watch.Target, watch.CreatedAt, watch.ExpiresAt)
}

// endedClaim claims a watch with the notice that its target has ended.
func endedClaim(s *Service, subject model.Session, out *[]reservedNotice) claimFunc {
	return noticeClaim(s, func() (model.Session, error) { return subject, nil },
		func(v model.Session) string { return completionBody(v, "ended", "") }, out)
}

// noticeClaim returns the claim for the watches of one subject. It saves the
// notice of each watch (the caller holds the journal lock) and, once the watch is
// removed, adds it to out to be delivered after the lock is released. subject is
// read at the first watch.
func noticeClaim(s *Service, subject func() (model.Session, error), body func(model.Session) string, out *[]reservedNotice) claimFunc {
	var from model.Session
	var read bool
	return func(watch Watch) (func(), error) {
		if !read {
			v, err := subject()
			if err != nil {
				return nil, err
			}
			from, read = v, true
		}
		notice, open, err := s.reserveNotice(watch, from, body(from))
		if err != nil || !open {
			return nil, err
		}
		return func() { *out = append(*out, notice) }, nil
	}
}

// reserveNotice saves the notice of one watch. The caller holds the journal lock.
// It returns true when the notice still needs deliverNotices: it is to be sent,
// or it was refused now and the caller may report that. It returns false when the
// watcher no longer exists, when the notice is held for an approval, and when an
// earlier call saved it and it was sent, held or refused since. A saved notice
// that was never sent (the process stopped before its watch was removed) is
// returned again.
func (s *Service) reserveNotice(watch Watch, subject model.Session, body string) (reservedNotice, bool, error) {
	current, err := s.Store.session(watch.Watcher)
	if errors.Is(err, os.ErrNotExist) {
		return reservedNotice{}, false, nil
	}
	if err != nil {
		return reservedNotice{}, false, err
	}
	id := noticeID(watch)
	if saved, err := s.Store.message(id); err == nil {
		if saved.Kind != model.NoticeKind || saved.From != watch.Target || saved.To != watch.Watcher {
			return reservedNotice{}, false, model.NewError(model.CodeInvalidIdentity, "saved watch notice identity mismatch")
		}
		// It goes to the registration it was saved for, or to none.
		current.Generation = saved.TargetGeneration
		return reservedNotice{msg: saved, target: current}, unsentNotice(saved), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return reservedNotice{}, false, err
	}
	at := model.Timestamp()
	msg := model.Message{
		Schema: recordSchema, ID: id, Kind: model.NoticeKind, From: subject.ID, FromName: subject.Name,
		FromLabel: "Zalki", To: current.ID, Body: body,
		TargetGeneration: current.Generation, CreatedAt: at, Status: model.StatusAttempting, History: model.OpenHistory(at),
	}
	if current.State == model.StateApproval {
		if err := approvals(s.Store).holdForApproval(&msg); err != nil {
			if moveErr := msg.SettleNotSent(model.ErrorCodeOf(err), err.Error()); moveErr != nil {
				return reservedNotice{}, false, moveErr
			}
		}
	}
	if err := approvals(s.Store).saveReservation(msg); err != nil {
		return reservedNotice{}, false, err
	}
	// A held notice is delivered later, when the prompt is answered.
	return reservedNotice{msg: msg, target: current}, !msg.IsQueuedForApproval(), nil
}

// unsentNotice reports whether the watch still owns the delivery attempt.
// Approval release saves an attempting record before dispatching it. The
// earlier held entry lets a watch retry leave that job with approval release.
func unsentNotice(msg model.Message) bool {
	if msg.Status != model.StatusAttempting || msg.Receipt != nil || msg.AcknowledgedAt != "" {
		return false
	}
	for _, entry := range msg.History {
		if entry.Held {
			return false
		}
	}
	return true
}

// deliverNotices sends the saved notices, outside the journal lock, and returns
// the first failure. A notice that was refused when it was saved is not sent. With
// checkReceipt, a receipt that carries an error is a failure too.
func (s *Service) deliverNotices(ctx context.Context, notices []reservedNotice, checkReceipt bool) error {
	var first error
	for _, n := range notices {
		msg, err := n.msg, error(nil)
		if msg.Status == model.StatusAttempting {
			msg, err = s.deliverReserved(ctx, n.msg, n.target)
		}
		if err == nil && checkReceipt && msg.Receipt != nil && msg.Receipt.Error != "" && !msg.IsQueuedForApproval() {
			err = model.NewError(model.CodeUnavailable, "completion notice was not delivered")
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *Service) notifyWatches(ctx context.Context, actor string, event agent.HookInput, life agent.Lifecycle, asOf time.Time, fences ...sessionFence) error {
	kind, ok := completionKind(event, life)
	if !ok {
		return nil
	}
	var notices []reservedNotice
	claim := noticeClaim(s, func() (model.Session, error) { return sessionUnderFence(s.Store, actor, fences...) },
		func(subject model.Session) string {
			return completionBody(subject, kind, statusLine(event.LastAssistantMessage))
		}, &notices)
	_, claimErr := consumeHookWatches(s.Store, actor, asOf, claim, fences...)
	if err := s.deliverNotices(ctx, notices, false); claimErr == nil {
		return err
	}
	return claimErr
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
// It also delivers the notices of noticeFailedTurns.
// A read error for one session does not stop the notices of the others; the
// error is returned at the end, and wins over a delivery failure.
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
	var first, hard error
	for _, subject := range exited {
		var notices []reservedNotice
		claim := endedClaim(s, subject, &notices)
		if _, err := s.Store.consumeWatches(subject.ID, time.Now(), claim); err != nil {
			hard = errors.Join(hard, err)
		}
		if err := s.deliverNotices(ctx, notices, true); err != nil && first == nil {
			first = err
		}
	}
	// The notices about failed turns are best effort here: only a failed delivery is
	// reported, and a damaged watch file is only logged.
	failedHard, failedFirst := noticeFailedTurns(ctx, s)
	if failedHard != nil {
		s.Store.logEvent(slog.LevelWarn, "list.failed_turn_notice", eventData{Err: failedHard})
	}
	if first == nil {
		first = failedFirst
	}
	if hard != nil {
		return hard
	}
	if first != nil {
		return &NoticeDeliveryError{Err: first}
	}
	return nil
}

func consumeHookWatches(s Store, actor string, asOf time.Time, claim claimFunc, fences ...sessionFence) ([]Watch, error) {
	if len(fences) == 0 {
		return s.consumeWatches(actor, asOf, claim)
	}
	var due []Watch
	err := s.locked(func() error {
		if _, err := sessionUnderFence(s, actor, fences...); err != nil {
			return err
		}
		var err error
		due, err = s.consumeWatchesLocked(actor, asOf, claim)
		return err
	})
	return due, err
}
