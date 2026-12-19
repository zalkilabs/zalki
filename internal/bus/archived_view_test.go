package bus

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// factsCodexAdapter is the stub Codex adapter that can say which chats are loaded
// and which are archived. A question it has no function for is not answered.
type factsCodexAdapter struct {
	stubCodexAdapter
	loaded   func(context.Context, []model.Session) map[string]bool
	archived func(context.Context, []model.Session) map[string]bool
}

func (a factsCodexAdapter) LoadedChats(ctx context.Context, sessions []model.Session) map[string]bool {
	return a.loaded(ctx, sessions)
}

func (a factsCodexAdapter) ArchivedChats(ctx context.Context, sessions []model.Session) map[string]bool {
	return a.archived(ctx, sessions)
}

func factsService(t *testing.T, adapter factsCodexAdapter) Service {
	t.Helper()
	registry, err := agent.NewRegistry(adapter, stubClaudeAdapter{}, stubCursorAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	return Service{Store: Store{dir: t.TempDir() + "/state", registry: registry}}
}

// archivedIs answers that exactly the given sessions are archived.
func archivedIs(ids ...model.Session) func(context.Context, []model.Session) map[string]bool {
	return func(_ context.Context, sessions []model.Session) map[string]bool {
		answers := map[string]bool{}
		for _, v := range sessions {
			for _, id := range ids {
				if v.ID == id.ID {
					answers[v.ID] = true
				}
			}
		}
		return answers
	}
}

// A chat that its client proves is archived shows the state "archived", when it
// is ready or busy and holds no approval. Nothing else about the rows changes
// and nothing is stored.
func TestAnArchivedChatShowsTheArchivedStateAndNothingElseChanges(t *testing.T) {
	var ready, busy, waiting, held, mine, active model.Session
	service := factsService(t, factsCodexAdapter{archived: func(ctx context.Context, sessions []model.Session) map[string]bool {
		return archivedIs(ready, busy, waiting, held, mine)(ctx, sessions)
	}})
	ready, _ = register(t, service.Store, "codex")
	busy, _ = register(t, service.Store, "codex")
	waiting, _ = register(t, service.Store, "codex")
	held, _ = register(t, service.Store, "codex")
	mine, _ = register(t, service.Store, "codex")
	active, _ = register(t, service.Store, "codex")
	other, _ := register(t, service.Store, "claude")
	rows := listed(t, service)
	before, err := service.Store.session(ready.ID)
	if err != nil {
		t.Fatal(err)
	}
	cannot := false
	for i := range rows {
		switch rows[i].ID {
		case busy.ID:
			rows[i].State, rows[i].LastTurn = model.StateBusy, "failed"
		case waiting.ID:
			rows[i].State, rows[i].ApprovalSince = model.StateApproval, "2026-12-19T00:00:00Z"
		case held.ID:
			rows[i].ApprovalHeld = 2
		case mine.ID:
			rows[i].Self = true
		case ready.ID:
			rows[i].IdleWake = &cannot
		}
	}
	given := append([]AgentInfo(nil), rows...)
	shown := service.ShowArchivedChats(t.Context(), rows)
	sameRows(t, given, shown)
	for _, id := range []string{ready.ID, busy.ID} {
		if got := rowOf(t, shown, id); got.State != "archived" {
			t.Fatalf("%s must show archived: %+v", id, got)
		}
	}
	for _, id := range []string{waiting.ID, held.ID, mine.ID, active.ID, other.ID} {
		if got, want := rowOf(t, shown, id), rowOf(t, given, id); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s must keep its row:\n got %+v\nwant %+v", id, got, want)
		}
	}
	// Apart from the state, an archived row is the row it was.
	for _, id := range []string{ready.ID, busy.ID} {
		got, want := rowOf(t, shown, id), rowOf(t, given, id)
		got.State, want.State = "", ""
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s changed more than its state:\n got %+v\nwant %+v", id, got, want)
		}
	}
	if !reflect.DeepEqual(rows, given) {
		t.Fatal("the rows that were given were changed")
	}
	sameStoredSession(t, service.Store, before)
}

// Only chats whose row can show the state are asked, and none when there is
// nothing to ask: the journal is not even opened.
func TestOnlyChatsThatCanShowTheStateAreAskedAboutArchive(t *testing.T) {
	var asked atomic.Int32
	service := factsService(t, factsCodexAdapter{archived: func(_ context.Context, sessions []model.Session) map[string]bool {
		asked.Add(int32(len(sessions)))
		return map[string]bool{}
	}})
	mine, _ := register(t, service.Store, "codex")
	waiting, _ := register(t, service.Store, "codex")
	held, _ := register(t, service.Store, "codex")
	asking, _ := register(t, service.Store, "codex")
	register(t, service.Store, "claude")
	rows := listed(t, service)
	for i := range rows {
		switch rows[i].ID {
		case mine.ID:
			rows[i].Self = true
		case waiting.ID:
			rows[i].State = model.StateApproval
		case held.ID:
			rows[i].ApprovalHeld = 1
		}
	}
	service.ShowArchivedChats(t.Context(), rows)
	if asked.Load() != 1 {
		t.Fatalf("%d chats were asked, want only %s", asked.Load(), asking.ID)
	}
	empty := factsService(t, factsCodexAdapter{archived: func(context.Context, []model.Session) map[string]bool {
		t.Fatal("nothing must be asked")
		return nil
	}})
	empty.ShowArchivedChats(t.Context(), nil)
	if _, err := os.Stat(empty.Store.dir); !os.IsNotExist(err) {
		t.Fatalf("the journal was opened: %v", err)
	}
}

// A chat that registered again after the listing is not asked about its old row.
func TestAChatThatRegisteredAgainIsNotMarkedArchivedFromItsOldRow(t *testing.T) {
	var chat model.Session
	var asked atomic.Int32
	service := factsService(t, factsCodexAdapter{archived: func(ctx context.Context, sessions []model.Session) map[string]bool {
		asked.Add(int32(len(sessions)))
		return archivedIs(chat)(ctx, sessions)
	}})
	chat, _ = register(t, service.Store, "codex")
	rows := listed(t, service)
	again := chat
	again.Generation = model.NewUUID()
	if err := service.Store.locked(func() error { return service.Store.saveSession(again) }); err != nil {
		t.Fatal(err)
	}
	shown := service.ShowArchivedChats(t.Context(), rows)
	if asked.Load() != 0 || rowOf(t, shown, chat.ID).State == "archived" {
		t.Fatalf("asked %d, row %+v", asked.Load(), rowOf(t, shown, chat.ID))
	}
}

// An answer that comes after the caller has gone changes nothing; one that comes in
// time stays when only the time limit ended.
func TestALateArchivedAnswerChangesNothing(t *testing.T) {
	var chat model.Session
	service := factsService(t, factsCodexAdapter{archived: func(ctx context.Context, sessions []model.Session) map[string]bool {
		<-ctx.Done()
		return archivedIs(chat)(ctx, sessions)
	}})
	chat, _ = register(t, service.Store, "codex")
	rows := listed(t, service)
	caller, cancel := context.WithCancel(t.Context())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if got := rowOf(t, service.ShowArchivedChats(caller, rows), chat.ID); got.State == "archived" {
		t.Fatalf("an answer after the caller left was used: %+v", got)
	}
}

// The budget is one limit for the questions of one listing.
func TestTheQuestionBudgetIsOneLimitForAllQuestions(t *testing.T) {
	ctx := WithQuestionBudget(t.Context())
	deadline, ok := ctx.Deadline()
	if ok {
		t.Fatalf("the budget must not cancel the caller: %v", deadline)
	}
	if limit := questionLimit(ctx); limit > loadedAskTotal || limit < loadedAskTotal-time.Second {
		t.Fatalf("limit %v", limit)
	}
	if limit := questionLimit(t.Context()); limit != loadedAskTotal {
		t.Fatalf("limit without a budget %v", limit)
	}
}

// ambiguousFixture has two chats with one name and a sender. The archived stub
// counts what it is asked.
type ambiguousFixture struct {
	service Service
	a, b    model.Session
	sender  model.Session
	key     string
	asked   *atomic.Int32
	proven  *[]model.Session
}

func newAmbiguousFixture(t *testing.T, kind string) ambiguousFixture {
	t.Helper()
	f := ambiguousFixture{asked: new(atomic.Int32), proven: new([]model.Session)}
	f.service = factsService(t, factsCodexAdapter{archived: func(ctx context.Context, sessions []model.Session) map[string]bool {
		f.asked.Add(int32(len(sessions)))
		return archivedIs(*f.proven...)(ctx, sessions)
	}})
	f.sender, f.key = register(t, f.service.Store, "claude")
	f.a, _ = register(t, f.service.Store, kind)
	f.b, _ = register(t, f.service.Store, kind)
	for _, v := range []*model.Session{&f.a, &f.b} {
		v.Name = "RMT-ep16"
		saved := *v
		if err := f.service.Store.locked(func() error { return f.service.Store.saveSession(saved) }); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f ambiguousFixture) send(t *testing.T, to string) error {
	t.Helper()
	_, err := f.service.Send(t.Context(), SendRequest{Actor: f.sender.ID, Capability: f.key, To: to, Body: "hello"})
	return err
}

func messageFiles(t *testing.T, store Store) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(store.dir, "messages"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return len(entries)
}

// The refusal of an ambiguous name marks a listed chat that its client proves is
// archived. The code stays the same, and nothing is reserved.
func TestTheAmbiguousNameRefusalMarksTheArchivedChat(t *testing.T) {
	f := newAmbiguousFixture(t, "codex")
	plain := f.send(t, "RMT-ep16")
	if plain == nil || model.ErrorCodeOf(plain) != model.CodeConflict || strings.Contains(plain.Error(), "archived") {
		t.Fatalf("without a proof: %v", plain)
	}
	*f.proven = []model.Session{f.a}
	marked := f.send(t, "RMT-ep16")
	if marked == nil || model.ErrorCodeOf(marked) != model.CodeConflict {
		t.Fatalf("with a proof: %v", marked)
	}
	text := marked.Error()
	if strings.Count(text, "archived") != 1 || !strings.Contains(text, f.a.ID+" (folder /workspace, active now, archived)") || strings.Contains(text, f.b.ID+" (folder /workspace, active now, archived)") {
		t.Fatalf("only the archived chat must be marked: %s", text)
	}
	if strings.ReplaceAll(text, ", archived", "") != plain.Error() {
		t.Fatalf("apart from the mark the refusal must be the same:\n%s\n%s", text, plain)
	}
	if messageFiles(t, f.service.Store) != 0 {
		t.Fatal("a refused send reserved a message")
	}
}

// Without a proof the original error comes back as it was. Two chats of a client
// that cannot say are never asked.
func TestWithoutAProofTheRefusalIsTheOriginalOne(t *testing.T) {
	f := newAmbiguousFixture(t, "codex")
	want := f.send(t, "RMT-ep16") // no archived chat is proven
	again := f.send(t, "RMT-ep16")
	if want == nil || again == nil || want.Error() != again.Error() {
		t.Fatalf("%v / %v", want, again)
	}
	direct := resolveError(t, f.service.Store, "RMT-ep16")
	if direct != want.Error() {
		t.Fatalf("the refusal differs from the resolver's:\n%s\n%s", direct, want)
	}
	other := newAmbiguousFixture(t, "claude")
	if err := other.send(t, "RMT-ep16"); err == nil || other.asked.Load() != 0 {
		t.Fatalf("a client that cannot say was asked %d times: %v", other.asked.Load(), err)
	}
}

// resolveError is the text of the resolver's refusal, as the store gives it.
func resolveError(t *testing.T, s Store, name string) string {
	t.Helper()
	var text string
	_ = s.locked(func() error {
		_, err := s.resolve(name)
		if err != nil {
			text = err.Error()
		}
		return nil
	})
	return text
}

// No question is asked for a send that does not end in the ambiguity refusal: bad
// authentication, a replay, an exact ID, a name with one match, an unknown name.
func TestNoQuestionIsAskedForASendThatIsNotAmbiguous(t *testing.T) {
	f := newAmbiguousFixture(t, "codex")
	*f.proven = []model.Session{f.a, f.b}
	if _, err := f.service.Send(t.Context(), SendRequest{Actor: f.sender.ID, Capability: "wrong", To: "RMT-ep16", Body: "hello"}); err == nil {
		t.Fatal("a wrong capability was accepted")
	}
	_ = f.send(t, f.a.ID)        // an exact ID
	_ = f.send(t, "nobody-here") // an unknown name
	single, _ := register(t, f.service.Store, "codex")
	single.Name = "only-one"
	if err := f.service.Store.locked(func() error { return f.service.Store.saveSession(single) }); err != nil {
		t.Fatal(err)
	}
	_ = f.send(t, "only-one")
	// A replay: a message that was accepted once, and whose name now has two matches.
	_, err := f.service.Send(t.Context(), SendRequest{Actor: f.sender.ID, Capability: f.key, To: "only-one", Body: "again", MessageID: "00000000-0000-4000-8000-000000000001"})
	if err != nil {
		t.Logf("first send: %v", err)
	}
	twin, _ := register(t, f.service.Store, "codex")
	twin.Name = "only-one"
	if err := f.service.Store.locked(func() error { return f.service.Store.saveSession(twin) }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Send(t.Context(), SendRequest{Actor: f.sender.ID, Capability: f.key, To: "only-one", Body: "again", MessageID: "00000000-0000-4000-8000-000000000001"}); err != nil {
		t.Logf("replay: %v", err)
	}
	if f.asked.Load() != 0 {
		t.Fatalf("%d chats were asked about a send that was not an ambiguity refusal", f.asked.Load())
	}
}

// With the time of the listing already over, the archived question is not asked
// and every row stays as it is.
func TestNoArchivedQuestionWhenTheTimeIsAlreadyOver(t *testing.T) {
	var asked atomic.Int32
	service := factsService(t, factsCodexAdapter{archived: func(context.Context, []model.Session) map[string]bool {
		asked.Add(1)
		return nil
	}})
	register(t, service.Store, "codex")
	rows := listed(t, service)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	if shown := service.ShowArchivedChats(over, rows); !reflect.DeepEqual(shown, rows) || asked.Load() != 0 {
		t.Fatalf("asked %d, rows %+v", asked.Load(), shown)
	}
}

// The question of a refusal waits at most the time limit of the questions. A client
// that never answers leaves the original refusal, unchanged.
func TestARefusalWaitsAtMostTheQuestionBudget(t *testing.T) {
	f := newAmbiguousFixture(t, "codex")
	plain := f.send(t, "RMT-ep16")
	stuck := factsService(t, factsCodexAdapter{archived: func(ctx context.Context, _ []model.Session) map[string]bool {
		<-ctx.Done()
		return nil
	}})
	sender, key := register(t, stuck.Store, "claude")
	for range 2 {
		chat, _ := register(t, stuck.Store, "codex")
		chat.Name = "RMT-ep16"
		if err := stuck.Store.locked(func() error { return stuck.Store.saveSession(chat) }); err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now()
	_, err := stuck.Send(t.Context(), SendRequest{Actor: sender.ID, Capability: key, To: "RMT-ep16", Body: "hello"})
	if err == nil || model.ErrorCodeOf(err) != model.CodeConflict || strings.Contains(err.Error(), "archived") {
		t.Fatalf("send = %v", err)
	}
	if took := time.Since(started); took > 4*time.Second {
		t.Fatalf("the refusal waited %v", took)
	}
	if plain == nil {
		t.Fatal("no plain refusal")
	}
}

// holdStored saves a hold count on the stored record of a chat, with the state
// that the test wants. The listed row of it need not show the hold.
func holdStored(t *testing.T, s Store, id string, state model.SessionState, held int) {
	t.Helper()
	v, err := s.session(id)
	if err != nil {
		t.Fatal(err)
	}
	v.State, v.ApprovalHeld = state, held
	if err := s.locked(func() error { return s.saveSession(v) }); err != nil {
		t.Fatal(err)
	}
}

// A stored record that holds approvals keeps its state on both ways to show it,
// even when its listed row does not show the hold. The refusal of an ambiguous
// name only describes the chats and still marks them.
func TestAStoredHoldKeepsTheStateEvenWhenTheRowDoesNotShowIt(t *testing.T) {
	var asked atomic.Int32
	var ready, busy model.Session
	service := factsService(t, factsCodexAdapter{archived: func(ctx context.Context, sessions []model.Session) map[string]bool {
		asked.Add(int32(len(sessions)))
		return archivedIs(ready, busy)(ctx, sessions)
	}})
	ready, _ = register(t, service.Store, "codex")
	busy, _ = register(t, service.Store, "codex")
	holdStored(t, service.Store, ready.ID, model.StateReady, 1)
	holdStored(t, service.Store, busy.ID, model.StateBusy, 2)
	rows := listed(t, service)
	for _, id := range []string{ready.ID, busy.ID} {
		if row := rowOf(t, rows, id); row.ApprovalHeld != 0 || row.State == model.StateApproval {
			t.Fatalf("the test needs a row that does not show the hold: %+v", row)
		}
	}
	shown := service.ShowArchivedChats(t.Context(), rows)
	for _, id := range []string{ready.ID, busy.ID} {
		if got := rowOf(t, shown, id); got.State == "archived" {
			t.Fatalf("a chat with held approvals shows archived: %+v", got)
		}
	}
	sessions := []model.Session{ready, busy}
	if got := service.ArchivedChats(t.Context(), sessions); len(got) != 0 {
		t.Fatalf("the list command would show %v as archived", got)
	}
	if asked.Load() != 0 {
		t.Fatalf("%d chats with held approvals were asked about", asked.Load())
	}
	// The refusal describes the chats; it does not act on a hold.
	if got := markArchivedInRefusal(t.Context(), service.Store, newAmbiguousName("x", []model.Session{ready, busy}, time.Now())); !strings.Contains(got.Error(), ready.ID+" (folder /workspace, active now, archived)") {
		t.Fatalf("the refusal = %v", got)
	}
}

// The time limit of one listing is shared by its questions, and the caller is
// still there when it ends: a client that answers at once keeps its answers when
// another client uses all the time, and the question after them is not asked.
func TestAnswersGivenInTimeAreKeptWhenAnotherClientUsesTheSharedLimit(t *testing.T) {
	var fast, slow model.Session
	var archivedCalls atomic.Int32
	service := factsService(t, factsCodexAdapter{
		loaded: func(ctx context.Context, sessions []model.Session) map[string]bool {
			answers := map[string]bool{}
			for _, v := range sessions {
				if v.ID == fast.ID {
					answers[v.ID] = false // not loaded, said at once
				}
			}
			<-ctx.Done() // the other profile runs to the end of the shared time
			return answers
		},
		archived: func(context.Context, []model.Session) map[string]bool {
			archivedCalls.Add(1)
			return nil
		},
	})
	fast, _ = register(t, service.Store, "codex")
	slow, _ = register(t, service.Store, "codex")
	rows := listed(t, service)
	started := time.Now()
	ctx := WithQuestionBudget(t.Context())
	shown := service.ShowArchivedChats(ctx, service.ShowLoadedChats(ctx, rows))
	if got := rowOf(t, shown, fast.ID); got.IdleWake == nil || *got.IdleWake {
		t.Fatalf("the answer that came in time was dropped: %+v", got)
	}
	if got := rowOf(t, shown, slow.ID); got.IdleWake != nil || got.State == "archived" {
		t.Fatalf("a chat without an answer changed: %+v", got)
	}
	if archivedCalls.Load() != 0 {
		t.Fatalf("%d archived questions were asked after the time was used", archivedCalls.Load())
	}
	if took := time.Since(started); took > 4*time.Second {
		t.Fatalf("the questions took %v", took)
	}
	// The same on the way of the list command.
	ctx = WithQuestionBudget(t.Context())
	sessions := []model.Session{fast, slow}
	if got := service.NotLoadedChats(ctx, sessions); !got[fast.ID] || got[slow.ID] {
		t.Fatalf("not loaded = %v", got)
	}
	if got := service.ArchivedChats(ctx, sessions); len(got) != 0 || archivedCalls.Load() != 0 {
		t.Fatalf("archived = %v after %d calls", got, archivedCalls.Load())
	}
}

// With one Codex chat and a chat of another client under one name, the refusal
// marks the Codex chat when it is archived and is the original text when not.
func TestAMixedAmbiguityMarksTheArchivedChatAndOtherwiseStaysAsItWas(t *testing.T) {
	var codex model.Session
	var proven atomic.Bool
	service := factsService(t, factsCodexAdapter{archived: func(ctx context.Context, sessions []model.Session) map[string]bool {
		if proven.Load() {
			return archivedIs(codex)(ctx, sessions)
		}
		return nil
	}})
	sender, key := register(t, service.Store, "claude")
	codex, _ = register(t, service.Store, "codex")
	other, _ := register(t, service.Store, "claude")
	for _, v := range []model.Session{codex, other} {
		v.Name = "RMT-ep16"
		if err := service.Store.locked(func() error { return service.Store.saveSession(v) }); err != nil {
			t.Fatal(err)
		}
	}
	send := func() string {
		_, err := service.Send(t.Context(), SendRequest{Actor: sender.ID, Capability: key, To: "RMT-ep16", Body: "hello"})
		if err == nil || model.ErrorCodeOf(err) != model.CodeConflict {
			t.Fatalf("send = %v", err)
		}
		return err.Error()
	}
	plain := send()
	if strings.Contains(plain, "archived") {
		t.Fatalf("no proof, but marked: %s", plain)
	}
	proven.Store(true)
	marked := send()
	if !strings.Contains(marked, codex.ID+" (folder /workspace, active now, archived)") || strings.Contains(marked, other.ID+" (folder /workspace, active now, archived)") {
		t.Fatalf("refusal = %s", marked)
	}
	if strings.ReplaceAll(marked, ", archived)", ")") != plain {
		t.Fatalf("the refusal changed more than the mark:\n%s\n%s", plain, marked)
	}
}

// A stored record that has turned to an approval since the listing keeps its
// state, even when no approval is counted and its listed row says ready.
func TestAStoredApprovalStateKeepsTheStateEvenWhenTheRowSaysReady(t *testing.T) {
	var asked atomic.Int32
	var chat model.Session
	service := factsService(t, factsCodexAdapter{archived: func(ctx context.Context, sessions []model.Session) map[string]bool {
		asked.Add(int32(len(sessions)))
		return archivedIs(chat)(ctx, sessions)
	}})
	chat, _ = register(t, service.Store, "codex")
	rows := listed(t, service)
	holdStored(t, service.Store, chat.ID, model.StateApproval, 0)
	if got := rowOf(t, service.ShowArchivedChats(t.Context(), rows), chat.ID); got.State == "archived" {
		t.Fatalf("a chat at an approval shows archived: %+v", got)
	}
	if got := service.ArchivedChats(t.Context(), []model.Session{chat}); len(got) != 0 {
		t.Fatalf("the list command would show %v as archived", got)
	}
	if asked.Load() != 0 {
		t.Fatalf("%d chats at an approval were asked about", asked.Load())
	}
}

// holdJournal keeps the journal lock for the given time and returns when it is held.
func holdJournal(t *testing.T, s Store, d time.Duration) {
	t.Helper()
	held := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.locked(func() error {
			close(held)
			time.Sleep(d)
			return nil
		})
	}()
	<-held
	t.Cleanup(func() { <-done })
}

// When the shared limit of a listing ends while the read of the stored records
// waits for the journal lock, no question is asked and nothing changes, on every
// way to ask.
func TestTheSharedLimitEndingDuringTheStoredReadEndsTheQuestion(t *testing.T) {
	var calls atomic.Int32
	var chat model.Session
	service := factsService(t, factsCodexAdapter{
		loaded: func(context.Context, []model.Session) map[string]bool {
			calls.Add(1)
			return map[string]bool{chat.ID: false}
		},
		archived: func(ctx context.Context, sessions []model.Session) map[string]bool {
			calls.Add(1)
			return archivedIs(chat)(ctx, sessions)
		},
	})
	chat, _ = register(t, service.Store, "codex")
	rows := listed(t, service)
	sessions := []model.Session{chat}
	ways := map[string]func(ctx context.Context) bool{
		"loaded view": func(ctx context.Context) bool {
			return rowOf(t, service.ShowLoadedChats(ctx, rows), chat.ID).IdleWake != nil
		},
		"archived view": func(ctx context.Context) bool {
			return rowOf(t, service.ShowArchivedChats(ctx, rows), chat.ID).State == "archived"
		},
		"not loaded for the list command": func(ctx context.Context) bool { return len(service.NotLoadedChats(ctx, sessions)) != 0 },
		"archived for the list command":   func(ctx context.Context) bool { return len(service.ArchivedChats(ctx, sessions)) != 0 },
	}
	for name, way := range ways {
		t.Run(name, func(t *testing.T) {
			ctx := WithQuestionBudget(t.Context())
			holdJournal(t, service.Store, loadedAskTotal+200*time.Millisecond)
			if way(ctx) {
				t.Fatal("an answer was used after the shared limit ended")
			}
			if calls.Load() != 0 {
				t.Fatalf("%d questions were asked after the shared limit ended", calls.Load())
			}
		})
	}
}
