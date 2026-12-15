package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// noticeFixture arms a watch of a codex watcher on a cursor target and records
// every delivery. The service delivers by a stub, so no client is needed.
type noticeFixture struct {
	service Service
	watcher model.Session
	key     string
	target  model.Session
	mu      sync.Mutex
	sent    []model.Message
}

func newNoticeFixture(t *testing.T) *noticeFixture {
	t.Helper()
	f := &noticeFixture{service: newTestService(t)}
	f.watcher, f.key, f.target, _ = registerPair(t, f.service.Store, "codex", "cursor")
	f.service.Deliver = func(_ context.Context, msg model.Message, _ model.Session) model.Receipt {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.sent = append(f.sent, msg)
		return model.NewReceipt(model.StatusSubmitted)
	}
	return f
}

func (f *noticeFixture) deliveries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

// arm watches the target, and exits makes the target's process end.
func (f *noticeFixture) arm(t *testing.T) string {
	t.Helper()
	if _, err := f.service.Watch(f.watcher.ID, f.key, f.target.ID); err != nil {
		t.Fatal(err)
	}
	path, err := f.service.Store.watchPath(f.watcher.ID, f.target.ID)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func exitTarget(t *testing.T, store Store, id string) {
	t.Helper()
	current, err := store.session(id)
	if err != nil {
		t.Fatal(err)
	}
	current.Owner = &model.ProcessRef{PID: 1 << 30, Start: "1", Role: "client"}
	if err := store.saveSession(current); err != nil {
		t.Fatal(err)
	}
}

// notices counts the saved notice messages for one watcher.
func notices(t *testing.T, store Store, to string) int {
	t.Helper()
	count := 0
	err := store.eachMessage(func(_ string, msg model.Message, readErr error) error {
		if readErr == nil && msg.Kind == model.NoticeKind && msg.To == to {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return count
}

// blockNotice makes the notice of the watch impossible to save: a folder sits
// where its message file would be, so the journal cannot read or write it. The
// returned function removes it.
func blockNotice(t *testing.T, store Store, watchPath string) func() {
	t.Helper()
	var watch Watch
	if err := readRecord(watchPath, &watch, &watch.Schema); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.dir, "messages")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, noticeID(watch)+".json")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
	}
}

// The notice is saved before the watch is removed: when it cannot be saved, the
// watch stays, and the next call sends the notice once.
func TestAnEndedNoticeThatCannotBeSavedKeepsItsWatch(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	unblock := blockNotice(t, f.service.Store, path)
	if err := f.service.NoticeExitedSessions(context.Background()); err == nil {
		t.Fatal("a notice that could not be saved was not reported")
	}
	if !fileExists(path) || f.deliveries() != 0 {
		t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
	}
	unblock()
	if err := f.service.NoticeExitedSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fileExists(path) || f.deliveries() != 1 || notices(t, f.service.Store, f.watcher.ID) != 1 {
		t.Fatalf("watch kept %v, deliveries %d, notices %d", fileExists(path), f.deliveries(), notices(t, f.service.Store, f.watcher.ID))
	}
}

// The same for the notice of a finished turn, which the hook sends.
func TestAFinishedTurnNoticeThatCannotBeSavedKeepsItsWatch(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	stop, _ := json.Marshal(map[string]any{
		"session_id": strings.TrimPrefix(f.target.ID, "cursor:"), "hook_event_name": "stop", "last_assistant_message": "done",
	})
	unblock := blockNotice(t, f.service.Store, path)
	_ = f.service.Hook(t.Context(), "cursor", bytes.NewReader(stop), &bytes.Buffer{})
	if !fileExists(path) || f.deliveries() != 0 {
		t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
	}
	unblock()
	if err := f.service.Hook(t.Context(), "cursor", bytes.NewReader(stop), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if fileExists(path) || f.deliveries() != 1 {
		t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
	}
}

// saveNoticeAndStop leaves what a process that stopped between the saved notice
// and the removed watch leaves: both are there and nothing was sent.
func saveNoticeAndStop(t *testing.T, f *noticeFixture, watchPath string) model.Message {
	t.Helper()
	var watch Watch
	if err := readRecord(watchPath, &watch, &watch.Schema); err != nil {
		t.Fatal(err)
	}
	subject, err := f.service.Store.session(f.target.ID)
	if err != nil {
		t.Fatal(err)
	}
	var notice reservedNotice
	err = f.service.Store.locked(func() (err error) {
		notice, _, err = f.service.reserveNotice(watch, subject, completionBody(subject, "ended", ""))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !fileExists(watchPath) || notices(t, f.service.Store, f.watcher.ID) != 1 {
		t.Fatal("the stopped state was not made")
	}
	return notice.msg
}

// notify runs the exit path twice: the second run must find nothing to do.
func (f *noticeFixture) notifyTwice(t *testing.T) {
	t.Helper()
	for range 2 {
		if err := f.service.NoticeExitedSessions(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestANoticeSavedBeforeAStopIsSentByTheNextCall(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	saved := saveNoticeAndStop(t, f, path)
	f.notifyTwice(t)
	if fileExists(path) || notices(t, f.service.Store, f.watcher.ID) != 1 || f.deliveries() != 1 || f.sent[0].ID != saved.ID {
		t.Fatalf("watch kept %v, notices %d, deliveries %d", fileExists(path), notices(t, f.service.Store, f.watcher.ID), f.deliveries())
	}
}

func TestASavedNoticeThatWasSentIsNotSentAgain(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	saved := saveNoticeAndStop(t, f, path)
	if _, err := f.service.Store.Finish(saved.ID, model.NewReceipt(model.StatusSubmitted)); err != nil {
		t.Fatal(err)
	}
	f.notifyTwice(t)
	if fileExists(path) || f.deliveries() != 0 {
		t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
	}
}

func TestAnAcknowledgedSavedNoticeIsNotSentAgain(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	saved := saveNoticeAndStop(t, f, path)
	acked, err := f.service.Store.Ack(f.watcher.ID, f.key, saved.ID)
	if err != nil || acked.AcknowledgedAt == "" || acked.Status != model.StatusAttempting || acked.Receipt != nil {
		t.Fatalf("expected acknowledged notice with no delivery attempt, got status %q, ack %q, error %v", acked.Status, acked.AcknowledgedAt, err)
	}
	f.notifyTwice(t)
	if fileExists(path) || notices(t, f.service.Store, f.watcher.ID) != 1 || f.deliveries() != 0 {
		t.Fatalf("watch kept %v, saved notices %d, deliveries %d", fileExists(path), notices(t, f.service.Store, f.watcher.ID), f.deliveries())
	}
}

// A notice that was refused before keeps that result: no second warning for it.
func TestASavedNoticeThatWasRefusedIsNotReportedAgain(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	saved := saveNoticeAndStop(t, f, path)
	refused := model.NewReceipt(model.StatusNotSent)
	refused.Error = "refused before"
	if _, err := f.service.Store.Finish(saved.ID, refused); err != nil {
		t.Fatal(err)
	}
	f.notifyTwice(t)
	if fileExists(path) || f.deliveries() != 0 {
		t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
	}
}

func TestASavedNoticeIsNotSentToANewRegistrationOfTheWatcher(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	saved := saveNoticeAndStop(t, f, path)
	watcher, err := f.service.Store.session(f.watcher.ID)
	if err != nil {
		t.Fatal(err)
	}
	watcher.Generation = newID()
	if err := f.service.Store.saveSession(watcher); err != nil {
		t.Fatal(err)
	}
	if err := f.service.NoticeExitedSessions(context.Background()); err == nil {
		t.Fatal("no warning for a notice that could not go out")
	}
	got, err := f.service.Store.message(saved.ID)
	if err != nil || got.Status != model.StatusNotSent || f.deliveries() != 0 {
		t.Fatalf("status %q, deliveries %d, %v", got.Status, f.deliveries(), err)
	}
}

// A notice goes out only after its watch is removed, so a removal that fails
// leaves both for the next call, and the notice is sent once in all.
func TestAWatchThatCannotBeRemovedSendsItsNoticeOnceLater(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes files from a read-only folder")
	}
	f := newNoticeFixture(t)
	path := f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	if err := os.Chmod(filepath.Dir(path), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(path), 0o700) })
	if err := f.service.NoticeExitedSessions(context.Background()); !errors.Is(err, os.ErrPermission) {
		t.Fatal("the removal error was not returned", err)
	}
	if !fileExists(path) || f.deliveries() != 0 {
		t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f.notifyTwice(t)
	if fileExists(path) || f.deliveries() != 1 {
		t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
	}
}

// A notice that was refused when it was saved goes to no transport; only the
// callers that report delivery failures hear of it.
func TestDeliverNoticesDoesNotSendARefusedNotice(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	saved := saveNoticeAndStop(t, f, path)
	refused := model.NewReceipt(model.StatusNotSent)
	refused.Error = "refused when saved"
	settled, err := f.service.Store.Finish(saved.ID, refused)
	if err != nil {
		t.Fatal(err)
	}
	notices := []reservedNotice{{msg: settled, target: f.watcher}}
	if err := f.service.deliverNotices(context.Background(), notices, true); err == nil {
		t.Fatal("a refused notice was not reported")
	}
	if err := f.service.deliverNotices(context.Background(), notices, false); err != nil || f.deliveries() != 0 {
		t.Fatalf("deliveries %d, %v", f.deliveries(), err)
	}
}

func TestAnEndedNoticeForAFullApprovalQueueIsADeliveryWarning(t *testing.T) {
	f := newNoticeFixture(t)
	f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	watcher, err := f.service.Store.session(f.watcher.ID)
	if err != nil {
		t.Fatal(err)
	}
	watcher.State, watcher.ApprovalHeld = model.StateApproval, approvalQueueCap
	if err := f.service.Store.saveSession(watcher); err != nil {
		t.Fatal(err)
	}
	var warning *NoticeDeliveryError
	if err := f.service.NoticeExitedSessions(context.Background()); !errors.As(err, &warning) {
		t.Fatal("a notice that was not sent gave no warning", err)
	}
	if f.deliveries() != 0 || notices(t, f.service.Store, f.watcher.ID) != 1 {
		t.Fatalf("deliveries %d, notices %d", f.deliveries(), notices(t, f.service.Store, f.watcher.ID))
	}
}

// The exit observer sends what it could claim also when another claim failed.
func TestTheExitObserverSendsTheClaimedNoticesWhenAnotherCannotBeSaved(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	second, key := register(t, f.service.Store, "claude")
	if _, err := f.service.Watch(second.ID, key, f.target.ID); err != nil {
		t.Fatal(err)
	}
	exitTarget(t, f.service.Store, f.target.ID)
	unblock := blockNotice(t, f.service.Store, path)
	defer unblock()
	(&exitObserver{service: &f.service}).notice(context.Background(), f.target.ID)
	if !fileExists(path) || f.deliveries() != 1 || f.sent[0].To != second.ID {
		t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
	}
}

// Several callers that see the same exit make one notice and one delivery.
func TestParallelCallsMakeOneEndedNotice(t *testing.T) {
	f := newNoticeFixture(t)
	f.arm(t)
	exitTarget(t, f.service.Store, f.target.ID)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.service.NoticeExitedSessions(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if f.deliveries() != 1 || notices(t, f.service.Store, f.watcher.ID) != 1 {
		t.Fatalf("deliveries %d, notices %d", f.deliveries(), notices(t, f.service.Store, f.watcher.ID))
	}
}

func TestNoticeIDFollowsTheWatchAndUsesTheReservedVersion(t *testing.T) {
	w := Watch{Watcher: "codex:a", Target: "cursor:b", CreatedAt: "2026-12-06T10:00:00Z", ExpiresAt: "2026-12-06T22:00:00Z"}
	id := noticeID(w)
	if _, err := model.UUID(id); err != nil || !reservedMessageID(id) || id != noticeID(w) {
		t.Fatalf("%q %v", id, err)
	}
	other := []Watch{w, w, w, w}
	other[0].Watcher, other[1].Target, other[2].CreatedAt, other[3].ExpiresAt = "codex:c", "cursor:d", "2026-12-06T10:00:01Z", "2026-12-06T22:00:01Z"
	seen := map[string]bool{id: true}
	for _, v := range other {
		seen[noticeID(v)] = true
	}
	if len(seen) != 5 {
		t.Fatalf("two inputs gave one ID: %v", seen)
	}
}

func TestStopAndExitRetryTheSameHeldWatchNotice(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes files from a read-only folder")
	}
	f := newNoticeFixture(t)
	path := f.arm(t)
	store := f.service.Store
	first := holdWatchThroughFailedRemoval(t, f, path)
	exitTarget(t, store, f.target.ID)
	f.notifyTwice(t)
	after, _, err := approvals(store).queuedApprovals(f.watcher.ID)
	count := notices(t, store, f.watcher.ID)
	if err != nil || len(after) != 1 || count != 1 || fileExists(path) || f.deliveries() != 0 {
		t.Fatalf("after exit, held %d, saved %d, watch %v, deliveries %d, error %v", len(after), count, fileExists(path), f.deliveries(), err)
	}
	if after[0].ID != first.ID || after[0].Body != first.Body || !strings.Contains(after[0].Body, "finished a turn") {
		t.Fatal("exit changed the saved completion notice")
	}
	if err := store.Update(f.watcher.ID, model.StateReady, false); err != nil {
		t.Fatal(err)
	}
	if err := f.service.releaseApprovalQueue(t.Context(), f.watcher.ID); err != nil {
		t.Fatal(err)
	}
	if f.deliveries() != 1 || f.sent[0].ID != first.ID {
		t.Fatalf("approval released %d deliveries, expected the original notice once", f.deliveries())
	}
}

func holdWatchThroughFailedRemoval(t *testing.T, f *noticeFixture, path string) model.Message {
	t.Helper()
	store := f.service.Store
	if err := store.Update(f.watcher.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err := f.service.notifyWatches(t.Context(), f.target.ID, agent.HookInput{Event: "Stop"}, agent.Lifecycle{}, time.Now())
	if !errors.Is(err, os.ErrPermission) || !fileExists(path) {
		t.Fatalf("expected failed removal with watch retained, got %v", err)
	}
	first, _, err := approvals(store).queuedApprovals(f.watcher.ID)
	if err != nil || len(first) != 1 || f.deliveries() != 0 {
		t.Fatalf("after Stop, held %d, deliveries %d, error %v", len(first), f.deliveries(), err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return first[0]
}

func TestExitLeavesTheWatchNoticeWithItsApprovalRelease(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root removes files from a read-only folder")
	}
	f := newNoticeFixture(t)
	path := f.arm(t)
	store := f.service.Store
	first := holdWatchThroughFailedRemoval(t, f, path)
	target, job := claimNativeWatchNotice(t, f, first.ID)

	exitTarget(t, store, f.target.ID)
	f.notifyTwice(t)
	before := f.deliveries()
	if _, err := f.service.deliverReserved(t.Context(), job, target); err != nil {
		t.Fatal(err)
	}
	count := notices(t, store, f.watcher.ID)
	if before != 0 || f.deliveries() != 1 || count != 1 || fileExists(path) {
		t.Fatalf("before release %d, total deliveries %d, saved %d, watch kept %v", before, f.deliveries(), count, fileExists(path))
	}
	if f.sent[0].ID != first.ID || f.sent[0].Body != first.Body {
		t.Fatal("approval release changed the original completion notice")
	}
}

// claimNativeWatchNotice runs the locked part of approval release and pauses
// before the native transport so the exit observer can retry the watch.
func claimNativeWatchNotice(t *testing.T, f *noticeFixture, id string) (model.Session, model.Message) {
	t.Helper()
	store := f.service.Store
	if err := store.Update(f.watcher.ID, model.StateReady, false); err != nil {
		t.Fatal(err)
	}
	var target model.Session
	var release approvalResolution
	if err := store.locked(func() error {
		var err error
		target, err = store.session(f.watcher.ID)
		if err != nil {
			return err
		}
		release, err = approvals(store).resolveApprovalQueue(target, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if target.Receive.HookDelivery || len(release.jobs) != 1 {
		t.Fatalf("expected one native approval job, got %d", len(release.jobs))
	}
	job := release.jobs[0]
	if job.ID != id || job.Status != model.StatusAttempting || job.Receipt != nil {
		t.Fatalf("approval job %s has status %s and receipt present %v", job.ID, job.Status, job.Receipt != nil)
	}
	return target, job
}

func TestSendRefusesAReservedWatchNoticeID(t *testing.T) {
	f := newNoticeFixture(t)
	var watch Watch
	if err := readRecord(f.arm(t), &watch, &watch.Schema); err != nil {
		t.Fatal(err)
	}
	id := noticeID(watch)
	_, err := f.service.Send(t.Context(), SendRequest{
		Actor: f.watcher.ID, Capability: f.key, To: f.target.ID, MessageID: id, Body: "ordinary message",
	})
	if model.ErrorCodeOf(err) != model.CodeInvalidInput || !strings.Contains(err.Error(), "reserved version") {
		t.Fatalf("expected reserved version refusal, got %v", err)
	}
	if _, err := f.service.Store.message(id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused send left a journal record: %v", err)
	}
}

func TestWatchRetryLeavesMismatchedRecordsAlone(t *testing.T) {
	tests := []struct {
		name string
		edit func(*model.Message)
	}{
		{"kind", func(msg *model.Message) { msg.Kind = "" }},
		{"subject", func(msg *model.Message) { msg.From = "cursor:" + newID() }},
		{"watcher", func(msg *model.Message) { msg.To = "codex:" + newID() }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newNoticeFixture(t)
			path := f.arm(t)
			store := f.service.Store
			exitTarget(t, store, f.target.ID)
			record := saveNoticeAndStop(t, f, path)
			test.edit(&record)
			if err := store.saveMessage(record); err != nil {
				t.Fatal(err)
			}
			if err := f.service.NoticeExitedSessions(t.Context()); model.ErrorCodeOf(err) != model.CodeInvalidIdentity {
				t.Fatalf("expected notice identity error, got %v", err)
			}
			if !fileExists(path) || f.deliveries() != 0 {
				t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
			}
			got, err := store.message(record.ID)
			if err != nil || got.Kind != record.Kind || got.From != record.From || got.To != record.To || got.Receipt != nil {
				t.Fatalf("retry changed the unrelated record, error %v", err)
			}
		})
	}
}

// A watcher that no longer exists gets no notice, and its watch is removed.
func TestAWatchOfAGoneWatcherIsRemovedWithoutANotice(t *testing.T) {
	f := newNoticeFixture(t)
	exitTarget(t, f.service.Store, f.target.ID)
	gone := "codex:" + newID()
	dir := filepath.Join(f.service.Store.dir, "watches", strings.ReplaceAll(f.target.ID, ":", "_"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strings.ReplaceAll(gone, ":", "_")+".json")
	now := time.Now().UTC()
	if err := writeJSON(path, Watch{Schema: recordSchema, Watcher: gone, Target: f.target.ID, CreatedAt: now.Add(-time.Minute).Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	if err := f.service.NoticeExitedSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fileExists(path) || f.deliveries() != 0 || notices(t, f.service.Store, gone) != 0 {
		t.Fatalf("watch kept %v, deliveries %d", fileExists(path), f.deliveries())
	}
}

// A watch file that cannot be read stops that session's watches, but not the
// notices of the other sessions. The error comes back at the end and is not a delivery warning.
func TestOneUnreadableWatchDoesNotStopTheNoticesOfOtherSessions(t *testing.T) {
	for _, badFirst := range []bool{true, false} {
		f := newNoticeFixture(t)
		other, _ := register(t, f.service.Store, "cursor")
		bad, good := f.target, other
		if !badFirst {
			bad, good = other, f.target
		}
		for _, v := range []model.Session{bad, good} {
			if _, err := f.service.Watch(f.watcher.ID, f.key, v.ID); err != nil {
				t.Fatal(err)
			}
		}
		badPath, err := f.service.Store.watchPath(f.watcher.ID, bad.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(badPath, []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		exitTarget(t, f.service.Store, bad.ID)
		exitTarget(t, f.service.Store, good.ID)
		err = f.service.NoticeExitedSessions(context.Background())
		var delivery *NoticeDeliveryError
		if err == nil || errors.As(err, &delivery) {
			t.Fatalf("badFirst=%v: want the read error, got %v", badFirst, err)
		}
		if f.deliveries() != 1 || !strings.Contains(f.sent[0].Body, good.ID) {
			t.Fatalf("badFirst=%v: the notice of the other session was lost: %d deliveries", badFirst, f.deliveries())
		}
		if !fileExists(badPath) {
			t.Fatalf("badFirst=%v: the unreadable watch was removed", badFirst)
		}
	}
}

// A watch whose notice cannot be saved stays, and the other watches on the same
// session are still handled. The error is reported.
func TestOneNoticeThatCannotBeSavedDoesNotStopTheOtherWatchesOfTheSession(t *testing.T) {
	for _, blockFirst := range []bool{true, false} {
		f := newNoticeFixture(t)
		second, secondKey := register(t, f.service.Store, "codex")
		pathOne := f.arm(t)
		if _, err := f.service.Watch(second.ID, secondKey, f.target.ID); err != nil {
			t.Fatal(err)
		}
		pathTwo, err := f.service.Store.watchPath(second.ID, f.target.ID)
		if err != nil {
			t.Fatal(err)
		}
		blocked, other, otherWatcher := pathOne, pathTwo, second.ID
		if !blockFirst {
			blocked, other, otherWatcher = pathTwo, pathOne, f.watcher.ID
		}
		unblock := blockNotice(t, f.service.Store, blocked)
		exitTarget(t, f.service.Store, f.target.ID)
		err = f.service.NoticeExitedSessions(context.Background())
		var delivery *NoticeDeliveryError
		if err == nil || errors.As(err, &delivery) {
			t.Fatalf("blockFirst=%v: want the save error, got %v", blockFirst, err)
		}
		if !fileExists(blocked) || fileExists(other) || f.deliveries() != 1 || notices(t, f.service.Store, otherWatcher) != 1 {
			t.Fatalf("blockFirst=%v: blocked kept %v, other kept %v, deliveries %d", blockFirst, fileExists(blocked), fileExists(other), f.deliveries())
		}
		unblock()
		if err := f.service.NoticeExitedSessions(context.Background()); err != nil {
			t.Fatal(err)
		}
		if fileExists(blocked) || f.deliveries() != 2 {
			t.Fatalf("blockFirst=%v: after the retry: blocked kept %v, deliveries %d", blockFirst, fileExists(blocked), f.deliveries())
		}
	}
}

// A watcher that waits for a permission prompt gets the notice held, not sent;
// the watch is still removed once, and the held notice is a saved message.
func TestAnEndedNoticeForAWatcherAtAPromptIsHeldNotSent(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	if err := f.service.Store.Update(f.watcher.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	exitTarget(t, f.service.Store, f.target.ID)
	if err := f.service.NoticeExitedSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fileExists(path) || f.deliveries() != 0 || notices(t, f.service.Store, f.watcher.ID) != 1 {
		t.Fatalf("watch kept %v, deliveries %d, notices %d", fileExists(path), f.deliveries(), notices(t, f.service.Store, f.watcher.ID))
	}
	held := false
	err := f.service.Store.eachMessage(func(_ string, msg model.Message, readErr error) error {
		if readErr == nil && msg.Kind == model.NoticeKind && msg.To == f.watcher.ID && msg.IsQueuedForApproval() {
			held = true
		}
		return nil
	})
	if err != nil || !held {
		t.Fatalf("the notice is not held for approval: %v", err)
	}
	// Held once: a second hold would count the same notice twice against the prompt.
	watcher, err := f.service.Store.session(f.watcher.ID)
	if err != nil || watcher.ApprovalHeld != 1 {
		t.Fatalf("held count %d, %v", watcher.ApprovalHeld, err)
	}
}

// A notice that could not be delivered is a delivery warning, not a read error. The
// watch is gone and the notice stays as a saved message with its error.
func TestAnEndedNoticeThatCannotBeDeliveredIsADeliveryWarning(t *testing.T) {
	f := newNoticeFixture(t)
	path := f.arm(t)
	f.service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.Receipt{At: model.Timestamp(), Status: model.StatusNotSent, Error: "transport failed"}
	}
	exitTarget(t, f.service.Store, f.target.ID)
	err := f.service.NoticeExitedSessions(context.Background())
	var delivery *NoticeDeliveryError
	if !errors.As(err, &delivery) {
		t.Fatalf("want a delivery warning, got %v", err)
	}
	if fileExists(path) || notices(t, f.service.Store, f.watcher.ID) != 1 {
		t.Fatalf("watch kept %v, notices %d", fileExists(path), notices(t, f.service.Store, f.watcher.ID))
	}
}
