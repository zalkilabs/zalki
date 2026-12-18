package bus

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// failedObserverBed is a service whose Codex chats are asked through ask, whose
// notices are counted, and a chat that is watched, busy and silent.
func failedObserverBed(t *testing.T, ask func(context.Context, model.Session) bool) (service Service, counter *noticeCounter, watcher, target model.Session) {
	t.Helper()
	service, _ = turnService(t, ask)
	counter = &noticeCounter{}
	service.Deliver = counter.hook
	watcher, target = failedChat(t, service)
	return service, counter, watcher, target
}

func TestAClaimedTickTellsTheWatcherOnce(t *testing.T) {
	var asked atomic.Int32
	service, counter, watcher, target := failedObserverBed(t, answerYes(&asked))
	runObserver(t, service, testSweep, newFakeExitSource().open)
	waitFor(t, "failed-turn notice", func() bool { return counter.count() == 1 })
	time.Sleep(200 * time.Millisecond) // more ticks
	if counter.count() != 1 || hasWatch(t, service.Store, watcher, target) {
		t.Fatalf("%d notices", counter.count())
	}
}

func TestAnOldServerRefreshingTheExitStampDoesNotStopTheCheck(t *testing.T) {
	var asked atomic.Int32
	service, counter, _, _ := failedObserverBed(t, answerYes(&asked))
	// An older server takes the exit stamp and knows no other: the check still runs.
	if !service.Store.claimObservation(time.Hour, time.Now()) {
		t.Fatal("the exit stamp was not taken")
	}
	o := newTickObserver(service)
	startFailedTurnCheck(t.Context(), o, time.Hour)
	o.worker.Wait()
	if counter.count() != 1 {
		t.Fatalf("%d notices", counter.count())
	}
}

func TestATickThatIsNotClaimedAsksNothing(t *testing.T) {
	var asked atomic.Int32
	service, counter, watcher, target := failedObserverBed(t, answerYes(&asked))
	if !claimFailedTurnStamp(t.Context(), service.Store, time.Hour) {
		t.Fatal("the stamp was not taken")
	}
	o := newTickObserver(service)
	startFailedTurnCheck(t.Context(), o, time.Hour)
	o.worker.Wait()
	if asked.Load() != 0 || counter.count() != 0 || !hasWatch(t, service.Store, watcher, target) {
		t.Fatalf("asked %d times", asked.Load())
	}
}

func TestTwoServersSendOneFailedTurnNotice(t *testing.T) {
	var asked atomic.Int32
	first, counter, _, _ := failedObserverBed(t, answerYes(&asked))
	second := Service{Store: first.Store, Deliver: counter.hook}
	runObserver(t, first, testSweep, newFakeExitSource().open)
	runObserver(t, second, testSweep, newFakeExitSource().open)
	waitFor(t, "failed-turn notice", func() bool { return counter.count() >= 1 })
	time.Sleep(300 * time.Millisecond)
	if counter.count() != 1 {
		t.Fatalf("%d notices", counter.count())
	}
}

func TestNothingIsLockedOrAskedWithoutALiveWatch(t *testing.T) {
	var asked atomic.Int32
	service, _ := turnService(t, answerYes(&asked))
	registerPair(t, service.Store, "claude", "codex")
	runObserver(t, service, testSweep, newFakeExitSource().open)
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Lstat(filepath.Join(service.Store.dir, failedTurnStampName)); !os.IsNotExist(err) || asked.Load() != 0 {
		t.Fatalf("the check took its stamp or asked without a watch: %v", err)
	}
}

func TestAnExitNoticeComesWhileAFailedTurnQuestionIsBlocked(t *testing.T) {
	var asking, answered atomic.Int32
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	service, counter, _, _ := failedObserverBed(t, func(context.Context, model.Session) bool {
		asking.Add(1)
		<-held // Only the test ends the question, not its time limit.
		answered.Add(1)
		return false
	})
	owner := selfOwner(t)
	_, _, exiting := watchedTarget(t, service, owner)
	fake := newFakeExitSource()
	runObserver(t, service, testSweep, fake.open)
	t.Cleanup(release) // Before the observer is stopped: it waits for the question.
	waitFor(t, "owner registration", func() bool { return fake.watchingProcess(*owner) })
	waitFor(t, "a blocked question", func() bool { return asking.Load() > 0 })
	setOwner(t, service.Store, exiting.ID, &deadOwner)
	fake.events <- procwatch.Event{Kind: procwatch.ProcessExited, Process: procwatch.Identity{PID: owner.PID, Start: owner.Start}}
	waitFor(t, "the exit notice while a question is blocked", func() bool { return counter.count() == 1 })
	if answered.Load() != 0 {
		t.Fatal("the question was already over")
	}
}

func TestTheObserverWaitsForTheRunningCheckAtShutdown(t *testing.T) {
	var finished atomic.Bool
	started := make(chan struct{}, 1)
	service, _, _, _ := failedObserverBed(t, func(context.Context, model.Session) bool {
		select {
		case started <- struct{}{}:
		default:
		}
		time.Sleep(300 * time.Millisecond) // a client that does not look at the context
		finished.Store(true)
		return false
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.observeExits(ctx, testSweep, newFakeExitSource().open)
	}()
	<-started
	cancel()
	<-done
	if !finished.Load() {
		t.Fatal("the observer returned while the check was still running")
	}
}

// stoppedObserver runs the observer until ctx ends and waits for it.
func stoppedObserver(ctx context.Context, t *testing.T, service Service, cancel context.CancelFunc, asked *atomic.Int32) {
	t.Helper()
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.observeExits(ctx, testSweep, newFakeExitSource().open)
	}()
	waitFor(t, "a question", func() bool { return asked.Load() > 0 })
	<-done
}

func TestWhenTheObserverStopsDuringTheQuestionNothingIsClaimed(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var asked atomic.Int32
	service, counter, watcher, target := failedObserverBed(t, func(context.Context, model.Session) bool {
		asked.Add(1)
		cancel() // the server stops while the client answers
		return true
	})
	stoppedObserver(ctx, t, service, cancel, &asked)
	if !hasWatch(t, service.Store, watcher, target) || counter.count() != 0 {
		t.Fatalf("a notice was claimed: %d", counter.count())
	}
}

func TestWhenTheObserverStopsDuringTheDeliveryTheNoticeIsStillDelivered(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var asked atomic.Int32
	service, counter, watcher, target := failedObserverBed(t, answerYes(&asked))
	service.Deliver = func(dctx context.Context, msg model.Message, v model.Session) model.Receipt {
		cancel() // the server stops while the notice is delivered
		if dctx.Err() != nil {
			return model.Receipt{Status: model.StatusNotSent, Error: "no time left"}
		}
		return counter.hook(dctx, msg, v)
	}
	stoppedObserver(ctx, t, service, cancel, &asked)
	if hasWatch(t, service.Store, watcher, target) || counter.count() != 1 {
		t.Fatalf("%d notices", counter.count())
	}
}

func TestAChatThatGaveNoAnswerIsNotRememberedByTheCheck(t *testing.T) {
	var asked atomic.Int32
	service, _, _, _ := failedObserverBed(t, func(context.Context, model.Session) bool { asked.Add(1); return false })
	runObserver(t, service, testSweep, newFakeExitSource().open)
	waitFor(t, "several questions", func() bool { return asked.Load() >= 3 })
	silentTurns.Lock()
	remembered := len(silentTurns.at)
	silentTurns.Unlock()
	if remembered != 0 {
		t.Fatalf("%d chats are remembered", remembered)
	}
}

func TestAPanicInTheCheckDoesNotStopTheObserver(t *testing.T) {
	var asked atomic.Int32
	service, counter, _, _ := failedObserverBed(t, func(context.Context, model.Session) bool {
		if asked.Add(1) == 1 {
			panic("a client adapter broke")
		}
		return false
	})
	owner := selfOwner(t)
	_, _, exiting := watchedTarget(t, service, owner)
	fake := newFakeExitSource()
	runObserver(t, service, testSweep, fake.open)
	waitFor(t, "a question after the panic", func() bool { return asked.Load() >= 2 })
	setOwner(t, service.Store, exiting.ID, &deadOwner)
	fake.events <- procwatch.Event{Kind: procwatch.ProcessExited, Process: procwatch.Identity{PID: owner.PID, Start: owner.Start}}
	waitFor(t, "the exit notice after the panic", func() bool { return counter.count() == 1 })
}

func TestADamagedWatchFileDoesNotStopTheObserver(t *testing.T) {
	var asked atomic.Int32
	service, counter, _, target := failedObserverBed(t, answerYes(&asked))
	damaged, err := service.Store.watchPath("claude:00000000-0000-4000-8000-000000000000", target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(damaged, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	owner := selfOwner(t)
	_, _, exiting := watchedTarget(t, service, owner)
	fake := newFakeExitSource()
	runObserver(t, service, testSweep, fake.open)
	waitFor(t, "a question", func() bool { return asked.Load() > 0 })
	setOwner(t, service.Store, exiting.ID, &deadOwner)
	fake.events <- procwatch.Event{Kind: procwatch.ProcessExited, Process: procwatch.Identity{PID: owner.PID, Start: owner.Start}}
	waitFor(t, "the exit notice", func() bool { return counter.count() >= 1 })
}

func TestAPanicInADeliveryHookDoesNotStopTheObserver(t *testing.T) {
	service, counter, _, _ := failedObserverBed(t, answerYes(new(atomic.Int32)))
	var panics atomic.Int32
	service.Deliver = func(ctx context.Context, msg model.Message, v model.Session) model.Receipt {
		if strings.Contains(msg.Body, "with an error") {
			panics.Add(1)
			panic("a delivery hook broke")
		}
		return counter.hook(ctx, msg, v)
	}
	owner := selfOwner(t)
	_, _, exiting := watchedTarget(t, service, owner)
	fake := newFakeExitSource()
	runObserver(t, service, testSweep, fake.open)
	waitFor(t, "the broken hook", func() bool { return panics.Load() > 0 })
	setOwner(t, service.Store, exiting.ID, &deadOwner)
	fake.events <- procwatch.Event{Kind: procwatch.ProcessExited, Process: procwatch.Identity{PID: owner.PID, Start: owner.Start}}
	waitFor(t, "the exit notice after the panic", func() bool { return counter.count() == 1 })
}

// A tick is also tested without a timer, so that each rule can be shown alone.
func tickOnce(t *testing.T, o *exitObserver) {
	t.Helper()
	startFailedTurnCheck(t.Context(), o, time.Hour)
	o.worker.Wait()
}

func newTickObserver(service Service) *exitObserver {
	return &exitObserver{service: &service, root: filepath.Join(service.Store.dir, "watches")}
}

// linkWatches moves the watches folder away and puts a link to it in its place.
// It returns the folder that now holds the watches.
func linkWatches(t *testing.T, store Store) string {
	t.Helper()
	folder := filepath.Join(store.dir, "watches")
	moved := filepath.Join(t.TempDir(), "watches")
	if err := os.Rename(folder, moved); err != nil {
		t.Error(err)
	}
	if err := os.Symlink(moved, folder); err != nil {
		t.Error(err)
	}
	return moved
}

func TestAWatchesFolderThatBecameALinkIsNotScanned(t *testing.T) {
	var asked atomic.Int32
	service, _, _, _ := failedObserverBed(t, answerYes(&asked))
	linkWatches(t, service.Store)
	tickOnce(t, newTickObserver(service))
	if asked.Load() != 0 {
		t.Fatal("the check looked into a link")
	}
}

func TestAWatchesFolderLinkedDuringTheQuestionKeepsTheWatch(t *testing.T) {
	var store Store
	var moved string
	service, counter, watcher, target := failedObserverBed(t, func(context.Context, model.Session) bool {
		moved = linkWatches(t, store)
		return true
	})
	store = service.Store
	watch := mustWatchPath(t, store, watcher.ID, target.ID)
	tickOnce(t, newTickObserver(service))
	kept := filepath.Join(moved, filepath.Base(filepath.Dir(watch)), filepath.Base(watch))
	if _, err := os.Lstat(kept); err != nil || counter.count() != 0 {
		t.Fatalf("the watch was taken through the link: %v, %d notices", err, counter.count())
	}
}

func TestATickReturnsAtOnceWhileAnotherServerHoldsTheStateLock(t *testing.T) {
	var asked atomic.Int32
	service, counter, watcher, target := failedObserverBed(t, answerYes(&asked))
	release := holdLockUntilReleased(t, service.Store)
	o := newTickObserver(service)
	returned := make(chan struct{})
	go func() {
		startFailedTurnCheck(t.Context(), o, time.Hour)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("the tick waited for the state lock")
	}
	if asked.Load() != 0 {
		t.Fatal("the check went on without the lock")
	}
	release()
	o.worker.Wait()
	if counter.count() != 1 || hasWatch(t, service.Store, watcher, target) {
		t.Fatalf("%d notices after the lock was free", counter.count())
	}
}

func TestACheckThatStartsAfterTheObserverStoppedTakesNoStampAndAsksNothing(t *testing.T) {
	var asked atomic.Int32
	service, _, _, _ := failedObserverBed(t, answerYes(&asked))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	o := newTickObserver(service)
	startFailedTurnCheck(ctx, o, time.Hour)
	o.worker.Wait()
	if _, err := os.Lstat(filepath.Join(service.Store.dir, failedTurnStampName)); !os.IsNotExist(err) || asked.Load() != 0 {
		t.Fatalf("the check took its stamp or asked after the stop: %v", err)
	}
}

// waitingCheck starts a check that has to wait for the state lock, as when
// another server holds it, and gives it time to get there.
func waitingCheck(ctx context.Context, t *testing.T, service Service) (o *exitObserver, release func()) {
	t.Helper()
	release = holdLockUntilReleased(t, service.Store)
	o = newTickObserver(service)
	startFailedTurnCheck(ctx, o, time.Hour)
	time.Sleep(300 * time.Millisecond)
	return o, release
}

func TestACheckThatWaitedSeesTheStampTakenInTheMeantime(t *testing.T) {
	var asked atomic.Int32
	service, _, _, _ := failedObserverBed(t, answerYes(&asked))
	o, release := waitingCheck(t.Context(), t, service)
	// Another server, which scanned later, gets the lock first and takes the stamp.
	stamp := filepath.Join(service.Store.dir, failedTurnStampName)
	if !takeStamp(service.Store, failedTurnStampName, time.Hour, time.Now()) {
		t.Fatal("the stamp was not taken")
	}
	taken, err := os.Stat(stamp)
	if err != nil {
		t.Fatal(err)
	}
	release()
	o.worker.Wait()
	after, err := os.Stat(stamp)
	if err != nil || asked.Load() != 0 || !after.ModTime().Equal(taken.ModTime()) {
		t.Fatalf("two servers claimed: asked %d, %v", asked.Load(), err)
	}
}

func TestACheckStoppedWhileItWaitsForTheStampTakesNone(t *testing.T) {
	var asked atomic.Int32
	service, _, _, _ := failedObserverBed(t, answerYes(&asked))
	ctx, cancel := context.WithCancel(t.Context())
	o, release := waitingCheck(ctx, t, service)
	cancel()
	release()
	o.worker.Wait()
	if _, err := os.Lstat(filepath.Join(service.Store.dir, failedTurnStampName)); !os.IsNotExist(err) || asked.Load() != 0 {
		t.Fatalf("a stopped server took the stamp or asked: %v", err)
	}
}

func TestAStampThatIsANamedPipeNeitherBlocksNorStopsTheSweep(t *testing.T) {
	store := fixtureStore(t)
	if err := privateDir(store.dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{observerStampName, failedTurnStampName} {
		if err := syscall.Mkfifo(filepath.Join(store.dir, name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	claimed := make(chan bool, 2)
	go func() {
		claimed <- store.claimObservation(time.Hour, time.Now())
		claimed <- claimFailedTurnStamp(context.Background(), store, time.Hour)
	}()
	for range 2 {
		select {
		case ok := <-claimed:
			if !ok {
				t.Fatal("a stamp that cannot be used suppressed the sweep")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the claim blocked on the named pipe")
		}
	}
}

func TestAPanicInTheLoopStopsTheRunningCheck(t *testing.T) {
	asking, stopped := make(chan struct{}, 1), make(chan error, 1)
	service, _, _, _ := failedObserverBed(t, func(ctx context.Context, _ model.Session) bool {
		select {
		case asking <- struct{}{}:
		default:
		}
		<-ctx.Done()
		select {
		case stopped <- ctx.Err():
		default:
		}
		return false
	})
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt { panic("transport bug") }
	owner := selfOwner(t)
	_, _, exiting := watchedTarget(t, service, owner)
	fake := newFakeExitSource()
	runObserver(t, service, testSweep, fake.open) // Its context lives until the test ends.
	waitFor(t, "owner registration", func() bool { return fake.watchingProcess(*owner) })
	<-asking
	setOwner(t, service.Store, exiting.ID, &deadOwner)
	fake.events <- procwatch.Event{Kind: procwatch.ProcessExited, Process: procwatch.Identity{PID: owner.PID, Start: owner.Start}}
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the question ended by its time limit, not by a stop: %v", err)
		}
	case <-time.After(testWait):
		t.Fatal("the question was not ended")
	}
}

// holdLockUntilReleased holds the state lock as another server would, until release is called.
func holdLockUntilReleased(t *testing.T, store Store) (release func()) {
	t.Helper()
	released, held, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_ = store.locked(func() error {
			close(held)
			<-released
			return nil
		})
	}()
	<-held
	var once sync.Once
	release = func() {
		once.Do(func() {
			close(released)
			<-done
		})
	}
	t.Cleanup(release)
	return release
}

func TestOnlyOneCheckRunsAtATime(t *testing.T) {
	var running, most, asked atomic.Int32
	release := make(chan struct{})
	service, _, _, _ := failedObserverBed(t, func(ctx context.Context, _ model.Session) bool {
		asked.Add(1)
		now := running.Add(1)
		for {
			seen := most.Load()
			if now <= seen || most.CompareAndSwap(seen, now) {
				break
			}
		}
		defer running.Add(-1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return false
	})
	o := newTickObserver(service)
	startFailedTurnCheck(t.Context(), o, time.Millisecond)
	waitFor(t, "the first question", func() bool { return asked.Load() == 1 })
	time.Sleep(5 * time.Millisecond)
	startFailedTurnCheck(t.Context(), o, time.Millisecond) // the stamp is old enough, so only the running check stops this one
	close(release)
	o.worker.Wait()
	if most.Load() != 1 || asked.Load() != 1 {
		t.Fatalf("most at once %d, asked %d", most.Load(), asked.Load())
	}
}
