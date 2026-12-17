package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// watchOn arms a watch of watcher on target that was made at the given time.
func watchOn(t *testing.T, store Store, watcher, target model.Session, madeAt time.Time) {
	t.Helper()
	err := store.saveWatch(Watch{Watcher: watcher.ID, Target: target.ID, CreatedAt: madeAt.UTC().Format(time.RFC3339Nano), ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
}

func hasWatch(t *testing.T, store Store, watcher, target model.Session) bool {
	t.Helper()
	path, err := store.watchPath(watcher.ID, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	var watch Watch
	return readRecord(path, &watch, &watch.Schema) == nil
}

// stopOfAnotherChat runs the Stop hook of an unrelated Claude chat.
func stopOfAnotherChat(t *testing.T, service Service) {
	t.Helper()
	other, _ := register(t, service.Store, "claude")
	stopHook(t, service, "claude", other.ID)
}

// listChats does what `zalki list` does before it prints: it looks for failed turns.
func listChats(t *testing.T, service Service) {
	t.Helper()
	if err := service.NoticeExitedSessions(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func noticesTo(sent *[]model.Message, watcher model.Session) []model.Message {
	var found []model.Message
	for _, msg := range *sent {
		if msg.To == watcher.ID && msg.Kind == model.NoticeKind {
			found = append(found, msg)
		}
	}
	return found
}

// failedChat is a watched Codex chat, busy and silent for five minutes, that is
// watched since three minutes.
func failedChat(t *testing.T, service Service) (watcher, target model.Session) {
	t.Helper()
	watcher, _, target, _ = registerPair(t, service.Store, "claude", "codex")
	busySince(t, service.Store, target.ID, 5*time.Minute)
	watchOn(t, service.Store, watcher, target, time.Now().Add(-3*time.Minute))
	return watcher, target
}

func TestTheListCommandTellsTheWatcherOnceThatTheTurnFailed(t *testing.T) {
	var asked atomic.Int32
	service, sent := turnService(t, answerYes(&asked))
	watcher, target := failedChat(t, service)
	before, err := service.Store.session(target.ID)
	if err != nil {
		t.Fatal(err)
	}
	listChats(t, service)
	notices := noticesTo(sent, watcher)
	if len(notices) != 1 || notices[0].From != target.ID || !strings.Contains(notices[0].Body, ") ended a turn with an error") {
		t.Fatalf("notices = %+v", notices)
	}
	if hasWatch(t, service.Store, watcher, target) {
		t.Fatal("the watch is still armed")
	}
	after, err := service.Store.session(target.ID)
	if err != nil || after.State != model.StateBusy || after.UpdatedAt != before.UpdatedAt || after.Generation != before.Generation {
		t.Fatalf("the chat was changed: %+v %v", after, err)
	}
	listChats(t, service)
	targetStop, _ := json.Marshal(map[string]any{"session_id": strings.TrimPrefix(target.ID, "codex:"), "hook_event_name": "Stop"})
	if err := service.Hook(t.Context(), "codex", bytes.NewReader(targetStop), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := len(noticesTo(sent, watcher)); got != 1 || asked.Load() != 1 {
		t.Fatalf("%d notices and %d questions after a second listing and a Stop of the chat itself, want 1 and 1", got, asked.Load())
	}
}

func TestAStopOfAnotherChatAsksNothingAndClaimsNothing(t *testing.T) {
	var asked atomic.Int32
	service, sent := turnService(t, answerYes(&asked))
	watcher, target := failedChat(t, service)
	stopOfAnotherChat(t, service)
	if asked.Load() != 0 || len(noticesTo(sent, watcher)) != 0 || !hasWatch(t, service.Store, watcher, target) {
		t.Fatalf("a Stop did a sweep: asked %d times", asked.Load())
	}
}

func TestTwoSweepsAtOnceSendOneNotice(t *testing.T) {
	var asked atomic.Int32
	service, sent := turnService(t, func(context.Context, model.Session) bool {
		asked.Add(1)
		time.Sleep(100 * time.Millisecond) // both questions are open before either claims
		return true
	})
	watcher, _ := failedChat(t, service)
	var wait sync.WaitGroup
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if hard, delivery := noticeFailedTurns(t.Context(), &service); hard != nil || delivery != nil {
				t.Errorf("sweep: %v %v", hard, delivery)
			}
		}()
	}
	wait.Wait()
	if got := len(noticesTo(sent, watcher)); got != 1 || asked.Load() != 2 {
		t.Fatalf("%d notices, %d questions; want 1 and 2", got, asked.Load())
	}
}

func TestAHookDuringTheQuestionGivesNoNotice(t *testing.T) {
	var store *Store
	var targetID string
	service, sent := turnService(t, func(context.Context, model.Session) bool {
		v, _ := store.session(targetID) // a hook of the chat comes in while the client answers
		v.UpdatedAt = time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
		if err := store.saveSession(v); err != nil {
			t.Error(err)
		}
		return true
	})
	store = &service.Store
	watcher, target := failedChat(t, service)
	targetID = target.ID
	if hard, delivery := noticeFailedTurns(t.Context(), &service); hard != nil || delivery != nil {
		t.Fatalf("sweep: %v %v", hard, delivery)
	}
	if len(noticesTo(sent, watcher)) != 0 || !hasWatch(t, service.Store, watcher, target) {
		t.Fatal("a notice was sent, or the watch was removed, for a chat that had a hook during the question")
	}
}

// changeWhileAsked makes the client change the stored chat while it answers yes.
func changeWhileAsked(t *testing.T, change func(*model.Session)) (Service, *[]model.Message, model.Session, model.Session) {
	t.Helper()
	var store *Store
	var targetID string
	service, sent := turnService(t, func(context.Context, model.Session) bool {
		v, err := store.session(targetID)
		if err != nil {
			t.Error(err)
		}
		change(&v)
		if err := store.saveSession(v); err != nil {
			t.Error(err)
		}
		return true
	})
	store = &service.Store
	watcher, target := failedChat(t, service)
	targetID = target.ID
	return service, sent, watcher, target
}

func TestAChatThatIsReadyOrReplacedDuringTheQuestionGivesNoNotice(t *testing.T) {
	for name, change := range map[string]func(*model.Session){
		"ready, same last activity": func(v *model.Session) { v.State = model.StateReady },
		"new registration":          func(v *model.Session) { v.Generation = model.NewUUID() },
	} {
		t.Run(name, func(t *testing.T) {
			service, sent, watcher, target := changeWhileAsked(t, change)
			if hard, delivery := noticeFailedTurns(t.Context(), &service); hard != nil || delivery != nil {
				t.Fatalf("sweep: %v %v", hard, delivery)
			}
			if len(noticesTo(sent, watcher)) != 0 || !hasWatch(t, service.Store, watcher, target) {
				t.Fatal("a notice was sent, or the watch was removed")
			}
		})
	}
}

func TestAWatchFromTheNextTurnStaysArmed(t *testing.T) {
	failure := time.Now().Add(-time.Minute).Truncate(time.Second)
	service, sent := turnServiceAt(t, func(context.Context, model.Session) bool { return true }, failure)
	store := service.Store
	_, _, target, _ := registerPair(t, store, "claude", "codex")
	busySince(t, store, target.ID, 5*time.Minute)
	early, _ := register(t, store, "claude")
	late, _ := register(t, store, "claude")
	watchOn(t, store, early, target, failure.Add(900*time.Millisecond))        // made in the second of the failure
	watchOn(t, store, late, target, failure.Add(time.Second+time.Millisecond)) // made for the next turn
	if hard, delivery := noticeFailedTurns(t.Context(), &service); hard != nil || delivery != nil {
		t.Fatalf("sweep: %v %v", hard, delivery)
	}
	if len(noticesTo(sent, early)) != 1 || hasWatch(t, store, early, target) {
		t.Fatal("the watch made in the second of the failure got no notice")
	}
	if len(noticesTo(sent, late)) != 0 || !hasWatch(t, store, late, target) {
		t.Fatal("the watch for the next turn was used up")
	}
}

func TestASlowClientKeepsTheTimeLimit(t *testing.T) {
	service, sent := turnService(t, func(ctx context.Context, _ model.Session) bool {
		<-ctx.Done()
		return true
	})
	watcher, target := failedChat(t, service)
	started := time.Now()
	listChats(t, service)
	if took := time.Since(started); took > turnAskTotal+noticeDeliverTotal {
		t.Fatalf("the listing took %v", took)
	}
	if len(noticesTo(sent, watcher)) != 0 || !hasWatch(t, service.Store, watcher, target) {
		t.Fatal("an answer that came after the time limit was used")
	}
}

func TestAFailedNoticeDeliveryIsOnlyADeliveryError(t *testing.T) {
	var asked atomic.Int32
	service, _ := turnService(t, answerYes(&asked))
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.Receipt{Status: model.StatusNotSent, Error: "unavailable"}
	}
	failedChat(t, service)
	var delivery *NoticeDeliveryError
	if err := service.NoticeExitedSessions(t.Context()); !errors.As(err, &delivery) {
		t.Fatalf("error = %v, want a delivery error", err)
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d times", asked.Load())
	}
}

func TestNothingIsAskedWithoutAWatchOnAStaleBusyChat(t *testing.T) {
	var asked atomic.Int32
	service, sent := turnService(t, answerYes(&asked))
	store := service.Store
	stopOfAnotherChat(t, service) // no watches folder at all
	watcher, _, fresh, _ := registerPair(t, store, "claude", "codex")
	busySince(t, store, fresh.ID, turnAskAfter-10*time.Second)
	watchOn(t, store, watcher, fresh, time.Now().Add(-time.Minute)) // busy, but not for two minutes
	readyTarget, _ := register(t, store, "codex")
	old := busySince(t, store, readyTarget.ID, time.Hour)
	old.State = model.StateReady
	if err := store.saveSession(old); err != nil {
		t.Fatal(err)
	}
	watchOn(t, store, watcher, readyTarget, time.Now().Add(-time.Minute)) // silent for an hour, but not busy
	expired, _ := register(t, store, "codex")
	busySince(t, store, expired.ID, time.Hour)
	if err := store.saveWatch(Watch{Watcher: watcher.ID, Target: expired.ID, CreatedAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano), ExpiresAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	other, _ := register(t, store, "claude")
	busySince(t, store, other.ID, time.Hour) // a client that cannot say that a turn failed
	watchOn(t, store, watcher, other, time.Now().Add(-time.Minute))
	stopOfAnotherChat(t, service)
	if err := service.NoticeExitedSessions(t.Context()); err != nil {
		t.Fatal(err)
	}
	if asked.Load() != 0 || len(*sent) != 0 {
		t.Fatalf("asked %d times, %d messages sent", asked.Load(), len(*sent))
	}
}

func TestAChatWithAHeldApprovalGetsNoFailedTurnNotice(t *testing.T) {
	var asked atomic.Int32
	service, sent := turnService(t, answerYes(&asked))
	watcher, _, target, _ := registerPair(t, service.Store, "claude", "codex")
	sender, key := register(t, service.Store, "cursor")
	if err := service.Store.Update(target.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: newID(), Body: "held"}); err != nil {
		t.Fatal(err)
	}
	busySince(t, service.Store, target.ID, time.Hour)
	watchOn(t, service.Store, watcher, target, time.Now().Add(-3*time.Minute))
	if hard, delivery := noticeFailedTurns(t.Context(), &service); hard != nil || delivery != nil {
		t.Fatalf("sweep: %v %v", hard, delivery)
	}
	if len(noticesTo(sent, watcher)) != 0 || !hasWatch(t, service.Store, watcher, target) {
		t.Fatal("the chat waits for a permission answer, but its watch was used")
	}
}

func TestASlowDeliveryKeepsItsOwnTimeLimit(t *testing.T) {
	var asked atomic.Int32
	service, _ := turnService(t, answerYes(&asked))
	service.Deliver = func(ctx context.Context, _ model.Message, _ model.Session) model.Receipt {
		<-ctx.Done()
		return model.Receipt{Status: model.StatusUnknownTimeout, Error: "timeout"}
	}
	watcher, target := failedChat(t, service)
	started := time.Now()
	hard, delivery := noticeFailedTurns(context.Background(), &service)
	if took := time.Since(started); took > noticeDeliverTotal+time.Second || hard != nil {
		t.Fatalf("the sweep took %v, hard error %v", took, hard)
	}
	if delivery == nil {
		t.Fatal("the failed delivery was not reported")
	}
	if hasWatch(t, service.Store, watcher, target) {
		t.Fatal("the notice was saved, so the watch must be gone and the notice is not repeated")
	}
}

// deliveries delivers like the transport, except that a notice to a slow watcher
// waits for the end of the time limit, and remembers what it was asked to deliver.
type deliveries struct {
	mu   sync.Mutex
	sent []model.Message
	slow map[string]bool
}

func (d *deliveries) deliver(ctx context.Context, msg model.Message, _ model.Session) model.Receipt {
	d.mu.Lock()
	d.sent = append(d.sent, msg)
	slow := d.slow[msg.To]
	d.mu.Unlock()
	if slow {
		<-ctx.Done()
		return model.Receipt{Status: model.StatusUnknownTimeout, Error: "timeout"}
	}
	if ctx.Err() != nil { // like the transport: no time left, nothing is tried
		return model.Receipt{Status: model.StatusNotSent, Error: "no time left"}
	}
	return model.NewReceipt(model.StatusSubmitted)
}

// allSaved returns the stored notices that were delivered to the session.
func (d *deliveries) allSaved(t *testing.T, store Store, to model.Session) []model.Message {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	var found []model.Message
	for _, msg := range d.sent {
		if msg.To == to.ID {
			saved, err := store.message(msg.ID)
			if err != nil {
				t.Fatal(err)
			}
			found = append(found, saved)
		}
	}
	if len(found) == 0 {
		t.Fatalf("no notice was delivered to %s", to.ID)
	}
	return found
}

// saved returns the stored notice that was delivered to the session.
func (d *deliveries) saved(t *testing.T, store Store, to model.Session) model.Message {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, msg := range d.sent {
		if msg.To == to.ID {
			saved, err := store.message(msg.ID)
			if err != nil {
				t.Fatal(err)
			}
			return saved
		}
	}
	t.Fatalf("no notice was delivered to %s", to.ID)
	return model.Message{}
}

func TestASlowWatcherDoesNotUseUpTheTimeOfTheOthers(t *testing.T) {
	var asked atomic.Int32
	service, _ := turnService(t, answerYes(&asked))
	watchers := make([]model.Session, 3)
	for i := range watchers {
		watchers[i], _ = register(t, service.Store, "claude")
	}
	// The notices of one chat go out in the order of the watcher IDs, so the
	// slow watchers come first and the fast one has to wait behind them if the
	// notices were delivered one after another.
	sort.Slice(watchers, func(i, j int) bool { return watchers[i].ID < watchers[j].ID })
	slow, slowToo, fast := watchers[0], watchers[1], watchers[2]
	// two failed chats; the first has two slow watchers and a fast one, the second a fast one
	_, first := failedChat(t, service)
	_, second := failedChat(t, service)
	watchOn(t, service.Store, slow, first, time.Now().Add(-3*time.Minute))
	watchOn(t, service.Store, slowToo, first, time.Now().Add(-3*time.Minute))
	watchOn(t, service.Store, fast, first, time.Now().Add(-3*time.Minute))
	watchOn(t, service.Store, fast, second, time.Now().Add(-3*time.Minute))
	sent := &deliveries{slow: map[string]bool{slow.ID: true, slowToo.ID: true}}
	service.Deliver = sent.deliver
	started := time.Now()
	if _, delivery := noticeFailedTurns(t.Context(), &service); delivery == nil {
		t.Fatal("the slow delivery was not reported")
	}
	if took := time.Since(started); took > noticeDeliverTotal+time.Second {
		t.Fatalf("the sweep took %v", took)
	}
	for _, got := range sent.allSaved(t, service.Store, fast) {
		if got.Status != model.StatusSubmitted {
			t.Fatalf("the fast watcher's notice ended as %s", got.Status)
		}
	}
	for _, watcher := range []model.Session{slow, slowToo} {
		if got := sent.saved(t, service.Store, watcher); got.Status == model.StatusNotSent {
			t.Fatal("the notice of a slow watcher was settled as not sent without a try")
		}
	}
}

func TestACancelledCallerClaimsNothing(t *testing.T) {
	for name, cancelAt := range map[string]string{"before the sweep": "before", "during the question": "during"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var asked atomic.Int32
			service, sent := turnService(t, func(context.Context, model.Session) bool {
				asked.Add(1)
				cancel()
				return true
			})
			watcher, target := failedChat(t, service)
			if cancelAt == "before" {
				cancel()
			}
			if hard, delivery := noticeFailedTurns(ctx, &service); hard != nil || delivery != nil {
				t.Fatalf("sweep: %v %v", hard, delivery)
			}
			if len(noticesTo(sent, watcher)) != 0 || !hasWatch(t, service.Store, watcher, target) {
				t.Fatal("a watch was claimed after the caller was cancelled")
			}
			if cancelAt == "before" && asked.Load() != 0 {
				t.Fatal("a question was asked after the caller was cancelled")
			}
		})
	}
}

func TestTheCallerEndsWhileTheClaimWaitsForTheLock(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	holding := make(chan struct{})
	var service Service
	var once sync.Once
	ask := func(context.Context, model.Session) bool {
		// Another process takes the lock while the question is answered.
		once.Do(func() {
			go func() {
				_ = service.Store.locked(func() error {
					close(holding)
					<-release
					return nil
				})
			}()
			<-holding
		})
		return true
	}
	var sent *[]model.Message
	service, sent = turnService(t, ask)
	watcher, target := failedChat(t, service)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if hard, delivery := noticeFailedTurns(ctx, &service); hard != nil || delivery != nil {
			t.Errorf("sweep: %v %v", hard, delivery)
		}
	}()
	<-holding
	time.Sleep(100 * time.Millisecond) // the claim now waits for the lock
	cancel()                           // the caller is gone
	close(release)
	<-done
	if len(noticesTo(sent, watcher)) != 0 || !hasWatch(t, service.Store, watcher, target) {
		t.Fatal("a claim was made after the caller ended while it waited for the lock")
	}
}

func TestAFailureTimeAheadOfTheClockDoesNotTakeAWatchMadeAfterTheQuestion(t *testing.T) {
	failure := time.Now().Add(30 * time.Second).Truncate(time.Second)
	var store *Store
	var late model.Session
	var target model.Session
	service, sent := turnServiceAt(t, func(context.Context, model.Session) bool {
		watchOn(t, *store, late, target, time.Now()) // made while the client answers
		return true
	}, failure)
	store = &service.Store
	late, _ = register(t, service.Store, "claude")
	early, target := failedChat(t, service)
	if hard, delivery := noticeFailedTurns(t.Context(), &service); hard != nil || delivery != nil {
		t.Fatalf("sweep: %v %v", hard, delivery)
	}
	if len(noticesTo(sent, early)) != 1 {
		t.Fatal("the watch made before the question got no notice")
	}
	if len(noticesTo(sent, late)) != 0 || !hasWatch(t, service.Store, late, target) {
		t.Fatal("a watch made after the question started was used")
	}
}

func TestADamagedWatchFileNeverFailsTheListCommand(t *testing.T) {
	var asked atomic.Int32
	service, sent := turnService(t, answerYes(&asked))
	watcher, target := failedChat(t, service)
	damaged, _ := register(t, service.Store, "claude")
	path, err := service.Store.watchPath(damaged.ID, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := service.NoticeExitedSessions(t.Context()); err != nil {
		t.Fatalf("the list command failed: %v", err)
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d times, the sweep did not run", asked.Load())
	}
	_ = watcher
	_ = sent
}

func TestAFinishedWatchLeavesNoLockAtEveryListing(t *testing.T) {
	var asked atomic.Int32
	service, _ := turnService(t, answerYes(&asked))
	store := service.Store
	watcher, _, target, _ := registerPair(t, store, "claude", "codex")
	busySince(t, store, target.ID, time.Hour)
	watchOn(t, store, watcher, target, time.Now().Add(-time.Minute))
	path, _ := store.watchPath(watcher.ID, target.ID)
	if err := os.Remove(path); err != nil { // a finished watch leaves its folder
		t.Fatal(err)
	}
	err := store.locked(func() error {
		done := make(chan []model.Session)
		go func() { done <- watchedStaleBusy(store, time.Now()) }()
		select {
		case found := <-done:
			if len(found) != 0 {
				t.Errorf("found %d chats without a watch", len(found))
			}
		case <-time.After(2 * time.Second):
			t.Error("the check waited for the journal lock")
		}
		return nil
	})
	if err != nil || asked.Load() != 0 {
		t.Fatalf("%v, asked %d times", err, asked.Load())
	}
}

func TestADeliveryKeepsItsOwnTimeAfterTheCallerIsDone(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	service, _ := turnService(t, func(context.Context, model.Session) bool {
		time.Sleep(150 * time.Millisecond)
		return true
	})
	watcher, _ := failedChat(t, service)
	var submitted atomic.Int32
	service.Deliver = func(dctx context.Context, _ model.Message, _ model.Session) model.Receipt {
		time.Sleep(400 * time.Millisecond) // the time of the caller is over when the delivery ends
		if dctx.Err() != nil {
			return model.Receipt{Status: model.StatusNotSent, Error: "no time left"}
		}
		submitted.Add(1)
		return model.NewReceipt(model.StatusSubmitted)
	}
	if hard, delivery := noticeFailedTurns(ctx, &service); hard != nil || delivery != nil {
		t.Fatalf("sweep: %v %v", hard, delivery)
	}
	_ = watcher
	if submitted.Load() != 1 {
		t.Fatal("a claimed notice was lost when the time of the caller ran out")
	}
}
