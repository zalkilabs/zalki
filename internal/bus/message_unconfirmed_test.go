package bus

import (
	"os"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// unconfirmedFixture is a sender and a hook-delivery chat; the store settles an open attempt after 30 minutes.
type unconfirmedFixture struct {
	emitFixture
	targetKey string
}

func newUnconfirmedFixture(t *testing.T) unconfirmedFixture {
	t.Helper()
	// fixtureStore builds a Store without the defaults, so the grace is set here as in a real store.
	store := fixtureStore(t).With(WithUnconfirmedAfter(DefaultUnconfirmedAfter))
	sender, key, target, targetKey := registerPair(t, store, "codex", "cursor")
	return unconfirmedFixture{emitFixture: emitFixture{store: store, target: target, sender: sender, key: key}, targetKey: targetKey}
}

// attempt stores an open attempt for the generation that started the given time ago.
func (f unconfirmedFixture) attempt(t *testing.T, ago time.Duration, generation string) model.Message {
	t.Helper()
	at := time.Now().Add(-ago).UTC().Format(time.RFC3339Nano)
	msg := model.Message{
		Schema: recordSchema, ID: newID(), From: f.sender.ID, To: f.target.ID, Body: "attempt", TargetGeneration: generation,
		CreatedAt: at, Status: model.StatusAttempting, History: model.OpenHistory(at),
	}
	if err := f.store.saveMessage(msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

// The ways a chat can be gone (or not), as functions of the fixture for the table of the prune test.
func retireChat(t *testing.T, f unconfirmedFixture)        { t.Helper(); f.retire(t) }
func replaceGeneration(t *testing.T, f unconfirmedFixture) { t.Helper(); f.otherGeneration(t) }
func deleteRecord(t *testing.T, f unconfirmedFixture)      { t.Helper(); f.removeRecord(t) }
func keepChat(*testing.T, unconfirmedFixture)              {}

func (f unconfirmedFixture) prune(t *testing.T) {
	t.Helper()
	if _, err := f.store.Prune(false, nil); err != nil {
		t.Fatal(err)
	}
}

func (f unconfirmedFixture) retire(t *testing.T) {
	t.Helper()
	if err := f.store.Update(f.target.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
}

func (f unconfirmedFixture) otherGeneration(t *testing.T) {
	t.Helper()
	current, err := f.store.session(f.target.ID)
	if err != nil {
		t.Fatal(err)
	}
	current.Generation = newID()
	if err := saveSessionFor(f.store, current, model.CauseRegister); err != nil {
		t.Fatal(err)
	}
}

func (f unconfirmedFixture) sessionPath(t *testing.T) string {
	t.Helper()
	path, err := f.store.sessionRecordPath(f.target.ID)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func (f unconfirmedFixture) removeRecord(t *testing.T) {
	t.Helper()
	if err := os.Remove(f.sessionPath(t)); err != nil {
		t.Fatal(err)
	}
}

func (f unconfirmedFixture) wantUnknown(t *testing.T, id string, unknown bool) model.Message {
	t.Helper()
	msg := f.read(t, id)
	if unknown != (msg.Status == model.StatusUnknownTimeout) {
		t.Fatalf("status %q, unknown wanted %v", msg.Status, unknown)
	}
	if unknown && (msg.Receipt == nil || msg.Receipt.Error != model.UnconfirmedNote || msg.History[len(msg.History)-1].Status != model.StatusUnknownTimeout) {
		t.Fatalf("an unknown outcome needs the public text and a history entry: %+v", msg)
	}
	return msg
}

// A prune gives an open attempt the outcome "unknown" when its chat is gone for sure and the grace is over:
// the record is retired, has another generation, or does not exist. Anything else stays an attempt.
func TestAPruneSettlesAnOpenAttemptOnlyForAChatThatIsGone(t *testing.T) {
	for name, test := range map[string]struct {
		prepare func(*testing.T, unconfirmedFixture)
		ago     time.Duration
		want    bool
	}{
		"retired chat":                   {retireChat, 31 * time.Minute, true},
		"chat with another generation":   {replaceGeneration, 31 * time.Minute, true},
		"chat without a record":          {deleteRecord, 31 * time.Minute, true},
		"live chat with the generation":  {keepChat, 48 * time.Hour, false},
		"retired chat, before the grace": {retireChat, 29 * time.Minute, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUnconfirmedFixture(t)
			msg := f.attempt(t, test.ago, f.target.Generation)
			test.prepare(t, f)
			f.prune(t)
			settled := f.wantUnknown(t, msg.ID, test.want)
			f.prune(t)
			if again := f.read(t, msg.ID); len(again.History) != len(settled.History) || again.Status != settled.Status {
				t.Fatalf("a second prune changed the message: %+v", again)
			}
		})
	}
}

// The grace is a setting: zero turns the rule off, and another value moves the limit.
func TestTheGraceOfAnOpenAttemptIsASetting(t *testing.T) {
	for name, test := range map[string]struct {
		grace time.Duration
		ago   time.Duration
		want  bool
	}{
		"off":           {0, 48 * time.Hour, false},
		"short grace":   {10 * time.Minute, 11 * time.Minute, true},
		"long grace":    {2 * time.Hour, time.Hour, false},
		"default grace": {DefaultUnconfirmedAfter, DefaultUnconfirmedAfter + time.Minute, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUnconfirmedFixture(t)
			f.store = f.store.With(WithUnconfirmedAfter(test.grace))
			msg := f.attempt(t, test.ago, f.target.Generation)
			f.retire(t)
			f.prune(t)
			f.wantUnknown(t, msg.ID, test.want)
		})
	}
	if got := StoreAt(t.TempDir()).unconfirmedAfter; got != 30*time.Minute {
		t.Fatalf("the default grace is %v", got)
	}
}

// A dry run changes nothing.
func TestADryRunPruneDoesNotSettleAnOpenAttempt(t *testing.T) {
	f := newUnconfirmedFixture(t)
	msg := f.attempt(t, time.Hour, f.target.Generation)
	f.retire(t)
	if _, err := f.store.Prune(true, nil); err != nil {
		t.Fatal(err)
	}
	f.wantUnknown(t, msg.ID, false)
}

// A message that is not an open attempt is never touched, even for a chat that is gone.
func TestOnlyAnOpenAttemptGetsTheUnknownOutcome(t *testing.T) {
	f := newUnconfirmedFixture(t)
	ids := map[model.DeliveryStatus]string{}
	for _, status := range []model.DeliveryStatus{model.StatusSubmitted, model.StatusTransportWritten, model.StatusUnknownWrite, model.StatusContextEmitted, model.StatusNotSent} {
		msg := f.attempt(t, 48*time.Hour, f.target.Generation)
		msg.Status = status
		msg.Receipt = &model.Receipt{At: msg.CreatedAt, Status: status}
		if err := f.store.saveMessage(msg); err != nil {
			t.Fatal(err)
		}
		ids[status] = msg.ID
	}
	held := f.attempt(t, 48*time.Hour, f.target.Generation)
	held.Held = true
	if err := f.store.saveMessage(held); err != nil {
		t.Fatal(err)
	}
	f.retire(t)
	f.prune(t)
	for status, id := range ids {
		if got := f.read(t, id); got.Status != status {
			t.Fatalf("a %s message became %s", status, got.Status)
		}
	}
	f.wantUnknown(t, held.ID, false)
}

// A receipt that arrives before the scan acts wins: the scan reads the message again under the lock.
func TestAReceiptThatArrivesFirstIsNeverOverwrittenByTheScan(t *testing.T) {
	f := newUnconfirmedFixture(t)
	listed := f.attempt(t, time.Hour, f.target.Generation)
	f.retire(t)
	// The scan listed the message as an attempt; before it acts, the transport writes a receipt.
	if _, err := f.store.Finish(listed.ID, model.Receipt{Status: model.StatusSubmitted}); err != nil {
		t.Fatal(err)
	}
	if n, err := settleUnconfirmed(f.store, listed, time.Now()); err != nil || n != 0 {
		t.Fatalf("a message with a receipt was settled: %d %v", n, err)
	}
	if got := f.read(t, listed.ID); got.Status != model.StatusSubmitted {
		t.Fatalf("status %s", got.Status)
	}
}

// An acknowledgement after the unknown outcome shows the message as read; later scans keep the outcome and the ack.
func TestALateAckAfterTheUnknownOutcomeStaysAndIsNeverOverwritten(t *testing.T) {
	f := newUnconfirmedFixture(t)
	late := f.attempt(t, time.Hour, f.target.Generation)
	f.otherGeneration(t)
	f.prune(t)
	f.wantUnknown(t, late.ID, true)
	acked, err := f.store.Ack(f.target.ID, f.targetKey, late.ID)
	if err != nil || acked.AcknowledgedAt == "" {
		t.Fatalf("the ack was refused: %+v %v", acked, err)
	}
	before := f.read(t, late.ID)
	f.prune(t)
	if after := f.read(t, late.ID); after.Status != model.StatusUnknownTimeout || after.AcknowledgedAt != before.AcknowledgedAt || len(after.History) != len(before.History) {
		t.Fatalf("the scan changed an acknowledged message: %+v", after)
	}
}

// A record that cannot be read proves nothing: the message stays an attempt.
func TestAnUnreadableChatRecordLeavesTheAttemptAlone(t *testing.T) {
	f := newUnconfirmedFixture(t)
	msg := f.attempt(t, time.Hour, f.target.Generation)
	if err := os.WriteFile(f.sessionPath(t), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := settleUnconfirmed(f.store, msg, time.Now()); err != nil || n != 0 {
		t.Fatalf("settled with an unreadable record: %d %v", n, err)
	}
	f.wantUnknown(t, msg.ID, false)
}

// The count of messages a prune would settle is read-only, follows the same rule, and is zero when the rule is off.
func TestTheCountOfUnconfirmedAttemptsChangesNothing(t *testing.T) {
	f := newUnconfirmedFixture(t)
	due, young := f.attempt(t, time.Hour, f.target.Generation), f.attempt(t, time.Minute, f.target.Generation)
	count := func(store Store) int {
		t.Helper()
		n, err := countUnconfirmed(store, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count(f.store) != 0 {
		t.Fatal("a live chat has no unconfirmed attempts")
	}
	// A message that a permission prompt released five minutes ago started a new attempt: it is not due yet.
	released := f.attempt(t, 5*time.Hour, f.target.Generation)
	released.History = []model.HistoryEntry{
		{At: released.CreatedAt, Status: model.StatusAttempting},
		{At: released.CreatedAt, Status: model.StatusApprovalBlocked, Held: true},
		{At: time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339Nano), Status: model.StatusAttempting},
	}
	if err := f.store.saveMessage(released); err != nil {
		t.Fatal(err)
	}
	f.retire(t)
	if count(f.store) != 1 || count(f.store.With(WithUnconfirmedAfter(0))) != 0 {
		t.Fatal("only the attempt past the grace counts, and none counts when the rule is off")
	}
	f.wantUnknown(t, due.ID, false)
	f.wantUnknown(t, young.ID, false)
	f.wantUnknown(t, released.ID, false)
	f.prune(t)
	if count(f.store) != 0 {
		t.Fatal("a settled attempt is not counted again")
	}
}
