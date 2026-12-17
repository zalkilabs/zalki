package bus

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// failingCodexAdapter is the stub Codex adapter that can also say that a turn failed.
type failingCodexAdapter struct {
	stubCodexAdapter
	ask func(context.Context, model.Session) bool
	// at is when the failure happened; the start of the current second when zero.
	at time.Time
}

// LastFailedTurn says the failure came at a.at when ask says yes.
func (a failingCodexAdapter) LastFailedTurn(ctx context.Context, v model.Session) (time.Time, bool) {
	at := a.at
	if at.IsZero() {
		at = time.Now().Truncate(time.Second)
	}
	return at, a.ask(ctx, v)
}

// turnService is a service whose Codex sessions are asked through ask. It also
// counts the messages that the transport got.
func turnService(t *testing.T, ask func(context.Context, model.Session) bool) (Service, *[]model.Message) {
	t.Helper()
	return turnServiceAt(t, ask, time.Time{})
}

// turnServiceAt is turnService with the time of the failure that the clients report.
func turnServiceAt(t *testing.T, ask func(context.Context, model.Session) bool, at time.Time) (Service, *[]model.Message) {
	t.Helper()
	silentTurns.Lock()
	silentTurns.at = map[string]time.Time{}
	silentTurns.Unlock()
	registry, err := agent.NewRegistry(failingCodexAdapter{ask: ask, at: at}, stubClaudeAdapter{}, stubCursorAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []model.Message
	store := Store{dir: t.TempDir() + "/state", registry: registry}
	service := Service{Store: store, Deliver: func(_ context.Context, msg model.Message, _ model.Session) model.Receipt {
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, msg)
		return model.NewReceipt(model.StatusSubmitted)
	}}
	return service, &sent
}

// busySince makes the session busy, with its last activity this long ago.
func busySince(t *testing.T, store Store, id string, age time.Duration) model.Session {
	t.Helper()
	v, err := store.session(id)
	if err != nil {
		t.Fatal(err)
	}
	v.State, v.UpdatedAt = model.StateBusy, time.Now().Add(-age).UTC().Format("2006-01-02T15:04:05.000000000Z")
	if err := store.saveSession(v); err != nil {
		t.Fatal(err)
	}
	return v
}

// listed returns the rows of a listing, as list_agents asks the bus for them.
func listed(t *testing.T, service Service) []AgentInfo {
	t.Helper()
	rows, _, err := service.DiscoverWithWarnings("", "")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// shown is listed, with the failed turns shown.
func shown(t *testing.T, service Service) []AgentInfo {
	t.Helper()
	return service.ShowFailedTurns("", "", listed(t, service))
}

func rowOf(t *testing.T, rows []AgentInfo, id string) AgentInfo {
	t.Helper()
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("%s is not listed", id)
	return AgentInfo{}
}

// stateFiles returns every file of the state folder with its bytes.
func stateFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func answerYes(asked *atomic.Int32) func(context.Context, model.Session) bool {
	return func(context.Context, model.Session) bool {
		asked.Add(1)
		return true
	}
}

func TestABusyChatWhoseClientSaysTheTurnFailedIsShownAsReadyAndNothingIsWritten(t *testing.T) {
	var asked atomic.Int32
	service, sent := turnService(t, answerYes(&asked))
	watcher, key, target, _ := registerPair(t, service.Store, "claude", "codex")
	before := busySince(t, service.Store, target.ID, 5*time.Minute)
	if got, err := service.Watch(watcher.ID, key, target.ID); err != nil || got.Status != "watching" {
		t.Fatalf("watch: %+v %v", got, err)
	}
	rows := listed(t, service)
	files := stateFiles(t, service.Store.dir)
	got := rowOf(t, service.ShowFailedTurns("", "", rows), target.ID)
	if got.State != "" || got.LastTurn != "failed" || got.UpdatedAt != rowOf(t, rows, target.ID).UpdatedAt {
		t.Fatalf("shown row = %+v, want ready after a failed turn, same last activity", got)
	}
	if rowOf(t, rows, target.ID).State != model.StateBusy {
		t.Fatal("the rows that were given were changed")
	}
	if !maps.Equal(files, stateFiles(t, service.Store.dir)) {
		t.Fatal("the state folder changed")
	}
	if after, err := service.Store.session(target.ID); err != nil || after.State != model.StateBusy || after.UpdatedAt != before.UpdatedAt || len(*sent) != 0 {
		t.Fatalf("stored = %+v %v, %d messages sent", after, err, len(*sent))
	}
	if again := rowOf(t, listed(t, service), target.ID); again.State != model.StateBusy || again.LastTurn != "" {
		t.Fatalf("the plain listing shows %+v; discovery must stay as it is", again)
	}
}

func TestABusyChatStaysBusyWhenTheClientDoesNotSayYes(t *testing.T) {
	var asked atomic.Int32
	service, _ := turnService(t, func(context.Context, model.Session) bool {
		asked.Add(1)
		return false
	})
	_, _, target, _ := registerPair(t, service.Store, "claude", "codex")
	busySince(t, service.Store, target.ID, 5*time.Minute)
	if got := rowOf(t, shown(t, service), target.ID); got.State != model.StateBusy || got.LastTurn != "" || asked.Load() != 1 {
		t.Fatalf("row = %+v, asked %d", got, asked.Load())
	}
}

func TestOnlyBusyRowsWithoutActivityForTwoMinutesAreAsked(t *testing.T) {
	var asked atomic.Int32
	service, sent := turnService(t, answerYes(&asked))
	store := service.Store
	fresh, _ := register(t, store, "codex")
	busySince(t, store, fresh.ID, turnAskAfter-10*time.Second)
	ready, _ := register(t, store, "codex")
	old := busySince(t, store, ready.ID, time.Hour)
	old.State = model.StateReady
	if err := store.saveSession(old); err != nil {
		t.Fatal(err)
	}
	retired, _ := register(t, store, "codex")
	busySince(t, store, retired.ID, time.Hour)
	if err := store.Update(retired.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	other, _ := register(t, store, "claude")
	busySince(t, store, other.ID, time.Hour)
	for _, row := range shown(t, service) {
		if row.LastTurn != "" {
			t.Fatalf("%s was shown after a failed turn", row.ID)
		}
	}
	if asked.Load() != 0 || len(*sent) != 0 {
		t.Fatalf("asked %d times for chats that must not be asked, %d messages sent", asked.Load(), len(*sent))
	}
}

func TestAChatThatReallyWaitsForAPermissionAnswerIsLeftAlone(t *testing.T) {
	var asked atomic.Int32
	service, sent := turnService(t, answerYes(&asked))
	sender, key, target, _ := registerPair(t, service.Store, "cursor", "codex")
	if err := service.Store.Update(target.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: newID(), Body: "held"}); err != nil {
		t.Fatal(err)
	}
	busySince(t, service.Store, target.ID, time.Hour) // stored busy, listed as approval because a message is held
	rows := listed(t, service)
	if rowOf(t, rows, target.ID).State != model.StateApproval {
		t.Fatalf("listed row = %+v", rowOf(t, rows, target.ID))
	}
	files := stateFiles(t, service.Store.dir)
	if got := rowOf(t, service.ShowFailedTurns("", "", rows), target.ID); got.State != model.StateApproval || got.LastTurn != "" {
		t.Fatalf("row = %+v, want approval", got)
	}
	if asked.Load() != 0 || len(*sent) != 0 || !maps.Equal(files, stateFiles(t, service.Store.dir)) {
		t.Fatalf("asked %d times, %d messages sent; the held message must stay held", asked.Load(), len(*sent))
	}
}

func TestOnlyRowsOfTheGivenListCanChange(t *testing.T) {
	var asked atomic.Int32
	service, _ := turnService(t, answerYes(&asked))
	_, _, target, _ := registerPair(t, service.Store, "claude", "codex")
	busySince(t, service.Store, target.ID, 5*time.Minute)
	listed(t, service) // the plain listing, history and replies never ask
	if got := service.ShowFailedTurns("", "", nil); len(got) != 0 || asked.Load() != 0 {
		t.Fatalf("rows = %v, asked %d", got, asked.Load())
	}
}

func TestAHookThatComesDuringTheQuestionShowsTheFreshRow(t *testing.T) {
	var store Store
	var target model.Session
	var asked atomic.Int32
	service, sent := turnService(t, func(context.Context, model.Session) bool {
		asked.Add(1)
		busySince(t, store, target.ID, 0) // a PostToolUse hook: busy again, activity now
		return true
	})
	store = service.Store
	_, _, target, _ = registerPair(t, store, "claude", "codex")
	busySince(t, store, target.ID, 5*time.Minute)
	got := rowOf(t, shown(t, service), target.ID)
	if got.State != model.StateBusy || got.LastTurn != "" || asked.Load() != 1 || len(*sent) != 0 {
		t.Fatalf("row = %+v, asked %d: the hook came after the question", got, asked.Load())
	}
}

func TestAYesIsNeverRememberedButASilenceIsForThirtySeconds(t *testing.T) {
	var asked atomic.Int32
	said := atomic.Bool{}
	said.Store(true)
	service, _ := turnService(t, func(context.Context, model.Session) bool {
		asked.Add(1)
		return said.Load()
	})
	_, _, target, _ := registerPair(t, service.Store, "claude", "codex")
	busySince(t, service.Store, target.ID, 5*time.Minute)
	for range 3 {
		if got := rowOf(t, shown(t, service), target.ID); got.State != "" || got.LastTurn != "failed" {
			t.Fatalf("row = %+v", got)
		}
	}
	if asked.Load() != 3 {
		t.Fatalf("asked %d times in three listings, want every time: a turn may have started without a hook", asked.Load())
	}
	said.Store(false)
	asked.Store(0)
	for range 3 {
		if got := rowOf(t, shown(t, service), target.ID); got.State != model.StateBusy || got.LastTurn != "" {
			t.Fatalf("row = %+v", got)
		}
	}
	if asked.Load() != 1 {
		t.Fatalf("asked %d times in three listings after a silence, want one", asked.Load())
	}
	busySince(t, service.Store, target.ID, 4*time.Minute) // other exact activity
	shown(t, service)
	if asked.Load() != 2 {
		t.Fatalf("asked %d times, want a new question for a new last activity", asked.Load())
	}
}

func TestASilenceIsKeyedByRegistrationAndExactActivity(t *testing.T) {
	now := time.Now()
	v := model.Session{ID: "codex:one", Generation: "gen-1", UpdatedAt: "2026-12-16T06:00:00.123456789Z"}
	rememberSilence(turnKey(v), now)
	if !askedSilently(turnKey(v), now.Add(turnAskAgain-time.Second)) {
		t.Fatal("a silence must be remembered for 30 seconds")
	}
	other := v
	other.Generation = "gen-2"
	if askedSilently(turnKey(other), now) {
		t.Fatal("a new registration must be asked")
	}
	other = v
	other.UpdatedAt = "2026-12-16T06:00:00.123456790Z"
	if askedSilently(turnKey(other), now) {
		t.Fatal("another exact activity must be asked")
	}
	if askedSilently(turnKey(v), now.Add(turnAskAgain)) {
		t.Fatal("a silence must be forgotten after 30 seconds")
	}
}

func TestAPermissionHoldThatComesDuringTheQuestionKeepsTheRowAsApproval(t *testing.T) {
	var store Store
	var sender model.Session
	var senderKey string
	var original model.Session
	service, sent := turnService(t, func(context.Context, model.Session) bool {
		// A hold arrives: the session is stored as approval, a message is held, and then the stored
		// busy state and the exact activity are back, as if nothing had changed in the record.
		if err := store.Update(original.ID, model.StateApproval, false); err != nil {
			t.Error(err)
		}
		if _, err := (&Service{Store: store}).Send(context.Background(), SendRequest{Actor: sender.ID, Capability: senderKey, To: original.ID, MessageID: newID(), Body: "held"}); err != nil {
			t.Error(err)
		}
		back, err := store.session(original.ID)
		if err != nil {
			t.Error(err)
		}
		back.State, back.UpdatedAt = model.StateBusy, original.UpdatedAt
		if err := store.saveSession(back); err != nil {
			t.Error(err)
		}
		return true
	})
	store = service.Store
	sender, senderKey, original, _ = registerPair(t, store, "cursor", "codex")
	original = busySince(t, store, original.ID, 5*time.Minute)
	got := rowOf(t, shown(t, service), original.ID)
	if got.State != model.StateApproval || got.LastTurn != "" || len(*sent) != 0 {
		t.Fatalf("row = %+v, %d messages sent: a hold that came during the question must show as approval", got, len(*sent))
	}
}

func TestAHookInTheSameSecondAsTheLastActivityIsNotMissed(t *testing.T) {
	var store Store
	var target model.Session
	service, _ := turnService(t, func(context.Context, model.Session) bool {
		stored, err := store.session(target.ID)
		if err != nil {
			t.Error(err)
		}
		at, err := time.Parse(time.RFC3339Nano, target.UpdatedAt)
		if err != nil {
			t.Error(err)
		}
		stored.UpdatedAt = at.Add(time.Nanosecond).UTC().Format("2006-01-02T15:04:05.000000000Z") // the row shows the same second
		if err := store.saveSession(stored); err != nil {
			t.Error(err)
		}
		return true
	})
	store = service.Store
	_, _, target, _ = registerPair(t, store, "claude", "codex")
	target = busySince(t, store, target.ID, 5*time.Minute)
	if got := rowOf(t, shown(t, service), target.ID); got.State != model.StateBusy || got.LastTurn != "" {
		t.Fatalf("row = %+v, want busy: another activity came in the same second as the one that was asked", got)
	}
}

// changeDuringTheQuestion runs a test in which change is done to the stored session while its client is
// asked, and the client says yes.
func changeDuringTheQuestion(t *testing.T, change func(store Store, id string)) (AgentInfo, bool) {
	t.Helper()
	var store Store
	var target model.Session
	service, _ := turnService(t, func(context.Context, model.Session) bool {
		change(store, target.ID)
		return true
	})
	store = service.Store
	_, _, target, _ = registerPair(t, store, "claude", "codex")
	target = busySince(t, store, target.ID, 5*time.Minute)
	for _, row := range shown(t, service) {
		if row.ID == target.ID {
			return row, true
		}
	}
	return AgentInfo{}, false
}

func TestAChatThatIsRemovedDuringTheQuestionIsNotShownAsReady(t *testing.T) {
	row, listedAgain := changeDuringTheQuestion(t, func(store Store, id string) {
		path, err := store.sessionPath(id)
		if err != nil {
			t.Error(err)
			return
		}
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	})
	if listedAgain && (row.LastTurn != "" || row.State == "") {
		t.Fatalf("row = %+v: a removed chat must not be marked", row)
	}
}

func TestAChatThatIsRetiredDuringTheQuestionIsNotShownAsReady(t *testing.T) {
	row, listedAgain := changeDuringTheQuestion(t, func(store Store, id string) {
		if err := store.Update(id, model.StateRetired, true); err != nil {
			t.Error(err)
		}
	})
	if !listedAgain || row.LastTurn != "" || row.State == "" {
		t.Fatalf("row = %+v, listed %v", row, listedAgain)
	}
}

func TestAHoldCountThatComesDuringTheQuestionKeepsTheRowUnmarked(t *testing.T) {
	row, listedAgain := changeDuringTheQuestion(t, func(store Store, id string) {
		stored, err := store.session(id)
		if err != nil {
			t.Error(err)
			return
		}
		stored.ApprovalHeld = 1 // a hold whose record cannot be read: the public row still shows busy
		if err := store.saveSession(stored); err != nil {
			t.Error(err)
		}
	})
	if !listedAgain || row.LastTurn != "" || row.State != model.StateBusy {
		t.Fatalf("row = %+v, listed %v: a stored hold count must keep the row unmarked", row, listedAgain)
	}
}

func TestAChatThatWaitsForAPromptDuringTheQuestionIsNotShownAsReady(t *testing.T) {
	row, listedAgain := changeDuringTheQuestion(t, func(store Store, id string) {
		stored, err := store.session(id)
		if err != nil {
			t.Error(err)
			return
		}
		stored.State = model.StateApproval // same registration, same exact last activity, no held message
		if err := store.saveSession(stored); err != nil {
			t.Error(err)
		}
	})
	if !listedAgain || row.LastTurn != "" || row.State != model.StateApproval {
		t.Fatalf("row = %+v, listed %v: a chat that waits for a prompt must not be shown as ready", row, listedAgain)
	}
}

func TestAChatThatIsReplacedInTheSameSecondDuringTheQuestionIsNotShownAsReady(t *testing.T) {
	row, listedAgain := changeDuringTheQuestion(t, func(store Store, id string) {
		stored, err := store.session(id)
		if err != nil {
			t.Error(err)
			return
		}
		stored.Generation = newID() // a new registration with the same last activity second
		if err := store.saveSession(stored); err != nil {
			t.Error(err)
		}
	})
	if !listedAgain || row.LastTurn != "" || row.State != model.StateBusy {
		t.Fatalf("row = %+v, listed %v: a new registration must not be marked", row, listedAgain)
	}
}

func TestAFailedChatStaysInTheDefaultListing(t *testing.T) {
	service, _ := turnService(t, func(context.Context, model.Session) bool { return true })
	_, _, target, _ := registerPair(t, service.Store, "claude", "codex")
	busySince(t, service.Store, target.ID, 400*24*time.Hour) // older than the time after which idle chats are hidden
	limits := SessionLimits{HideIdleAfter: DefaultHideIdleAfter}
	rows, hidden := limits.HideIdleRows(shown(t, service), time.Now())
	if hidden != 0 || rowOf(t, rows, target.ID).LastTurn != "failed" {
		t.Fatalf("hidden %d, rows %+v", hidden, rows)
	}
	plain := rowOf(t, listed(t, service), target.ID)
	plain.State = ""
	if _, hidden := limits.HideIdleRows([]AgentInfo{plain}, time.Now()); hidden != 1 {
		t.Fatal("a ready row with no failed turn must still be hidden after the idle time")
	}
}

func TestAllQuestionsOfOneListingShareOneTimeLimitAndTheOthersAreAskedNext(t *testing.T) {
	var mu sync.Mutex
	askedIDs := map[string]int{}
	var running, most atomic.Int32
	service, _ := turnService(t, func(ctx context.Context, v model.Session) bool {
		mu.Lock()
		askedIDs[v.ID]++
		mu.Unlock()
		now := running.Add(1)
		defer running.Add(-1)
		for {
			seen := most.Load()
			if now <= seen || most.CompareAndSwap(seen, now) {
				break
			}
		}
		<-ctx.Done() // a client that never answers
		return false
	})
	for range turnAskParallel + 2 {
		v, _ := register(t, service.Store, "codex")
		busySince(t, service.Store, v.ID, 5*time.Minute)
	}
	started := time.Now()
	rows := shown(t, service)
	if took := time.Since(started); took > turnAskTotal+time.Second {
		t.Fatalf("a listing with silent clients took %v, the limit for all questions is %v", took, turnAskTotal)
	}
	if len(rows) != turnAskParallel+2 || most.Load() != turnAskParallel {
		t.Fatalf("%d rows, %d clients asked at the same time, want %d", len(rows), most.Load(), turnAskParallel)
	}
	mu.Lock()
	first := len(askedIDs)
	mu.Unlock()
	if first != turnAskParallel {
		t.Fatalf("%d chats were asked in the first listing, want %d: no question starts after the time is over", first, turnAskParallel)
	}
	shown(t, service)
	mu.Lock()
	defer mu.Unlock()
	if len(askedIDs) != turnAskParallel+2 {
		t.Fatalf("%d chats were asked after two listings, want all %d", len(askedIDs), turnAskParallel+2)
	}
	for id, times := range askedIDs {
		if times != 1 {
			t.Fatalf("%s was asked %d times; the chats asked in the first listing are left alone for 30 seconds", id, times)
		}
	}
}

func TestAChatThatWasNeverAskedIsNotRemembered(t *testing.T) {
	service, _ := turnService(t, func(ctx context.Context, _ model.Session) bool { <-ctx.Done(); return false })
	sessions := make([]model.Session, 0, turnAskParallel+1)
	for range turnAskParallel + 1 {
		v, _ := register(t, service.Store, "codex")
		sessions = append(sessions, busySince(t, service.Store, v.ID, 5*time.Minute))
	}
	askFailedTurns(t.Context(), service.Store, sessions, time.Now(), true)
	unasked := 0
	for _, v := range sessions {
		if !askedSilently(turnKey(v), time.Now()) {
			unasked++
		}
	}
	if unasked != 1 {
		t.Fatalf("%d chats were not remembered, want exactly the one that was never asked", unasked)
	}
}

func TestNothingIsAskedOrRememberedAfterTheTimeLimit(t *testing.T) {
	var asks atomic.Int32
	service, _ := turnService(t, func(context.Context, model.Session) bool { asks.Add(1); return true })
	v, _ := register(t, service.Store, "codex")
	session := busySince(t, service.Store, v.ID, 5*time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// A free slot and an expired limit are both ready, and select picks one at
	// random. Without the check a round gets through half of the time, so 40
	// rounds make a miss as unlikely as 2^-40.
	for range 40 {
		if failed := askFailedTurnsWithin(ctx, ctx, service.Store, []model.Session{session}, time.Now(), true); len(failed) != 0 {
			t.Fatal("a chat was reported after the time limit")
		}
	}
	if asks.Load() != 0 {
		t.Fatalf("%d questions were started after the time limit", asks.Load())
	}
	if askedSilently(turnKey(session), time.Now()) {
		t.Fatal("a chat that was never asked is remembered as silent")
	}
}

// afterOneCheck is a context that is open for its first look and over after that.
type afterOneCheck struct {
	context.Context
	looks atomic.Int32
}

func (c *afterOneCheck) Done() <-chan struct{} {
	if c.looks.Add(1) == 1 {
		return make(chan struct{})
	}
	return closedChannel
}

func (c *afterOneCheck) Err() error {
	if c.looks.Load() > 1 {
		return context.Canceled
	}
	return nil
}

var closedChannel = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

func TestAContextThatEndsAfterTheScanStartsNoQuestion(t *testing.T) {
	var asks atomic.Int32
	service, _ := turnService(t, func(context.Context, model.Session) bool { asks.Add(1); return true })
	failedChat(t, service)
	ctx := &afterOneCheck{Context: t.Context()}
	noticeFailedTurns(ctx, &service)
	if asks.Load() != 0 {
		t.Fatalf("%d questions were started after the context ended", asks.Load())
	}
}

func TestAQuestionCutOffByTheCallerIsNotRemembered(t *testing.T) {
	started := make(chan struct{}, 1)
	service, _ := turnService(t, func(ctx context.Context, _ model.Session) bool {
		started <- struct{}{}
		<-ctx.Done()
		return false
	})
	v, _ := register(t, service.Store, "codex")
	session := busySince(t, service.Store, v.ID, 5*time.Minute)
	caller, cancel := context.WithCancel(t.Context())
	go func() { <-started; cancel() }()
	askFailedTurns(caller, service.Store, []model.Session{session}, time.Now(), true)
	if askedSilently(turnKey(session), time.Now()) {
		t.Fatal("a question that the caller cut off is remembered as silent")
	}
}

func TestAQuestionThatUsedUpOurOwnTimeIsRemembered(t *testing.T) {
	service, _ := turnService(t, func(ctx context.Context, _ model.Session) bool { <-ctx.Done(); return false })
	v, _ := register(t, service.Store, "codex")
	session := busySince(t, service.Store, v.ID, 5*time.Minute)
	askFailedTurns(t.Context(), service.Store, []model.Session{session}, time.Now(), true)
	if !askedSilently(turnKey(session), time.Now()) {
		t.Fatal("a question that used up our own time limit is not remembered")
	}
}
