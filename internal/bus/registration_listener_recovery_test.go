package bus

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

func TestVerifiedOwnerReturningFromOwnerLossNeedsTypedRepair(t *testing.T) {
	for _, owner := range []string{"same owner", "different owner"} {
		t.Run(owner, func(t *testing.T) {
			store, chat, key := newListenerRegistration(t)
			oldCode := listenerStartCode(t, store, chat.ID, key)
			returning := recoveryOwner(t, chat, owner)
			// If the first publication fails before the session changes, the
			// existing owner and its history must both remain available.
			restore := makeListenerDirectoryReadOnly(t, filepath.Join(store.dir, "sessions"))
			assertGrokLoadPermissionFailure(t, store, chat, nil)
			requireGrokOwner(t, store, chat, chat.Owner)
			if _, err := peekListenOffer(store, chat.ID); err != nil || boundListenerCycle(store, chat).CycleID == "" {
				t.Fatalf("failed ownerless write disturbed the original wake: %v", err)
			}
			restore()

			requireGrokLoad(t, store, chat, nil)
			assertGrokCodeRefused(t, store, chat, oldCode)
			current := requireGrokLoad(t, store, chat, &returning)
			assertGrokNeedsRepair(t, store, current, key)
			assertGrokCodeRefused(t, store, current, oldCode)
			assertGrokNextHookDelivery(t, store, current, key)
			repaired := repairGrokListener(t, store, current)
			assertGrokCodeRefused(t, store, repaired, oldCode)
		})
	}
}

func TestCommittedOwnerLossFencesAnArmedGrokHelper(t *testing.T) {
	store, chat, lease := listenerWaitingToArm(t)
	if err := lease.Arm(listenSocket(t)); err != nil {
		t.Fatal(err)
	}
	restore := makeListenerDirectoryReadOnly(t, filepath.Join(store.dir, "sessions"))
	assertGrokLoadPermissionFailure(t, store, chat, nil)
	if !lease.Held() || listeners(store).listenerStatus(mustSession(t, store, chat.ID)) != model.ListenerRunning {
		t.Fatal("a write that stopped before publication lost the incumbent listener")
	}
	restore()
	requireGrokLoad(t, store, chat, nil)
	if lease.Held() || lease.Idle() {
		t.Fatal("the published ownerless session still held the old helper")
	}
	if _, err := lease.ValidateDelivery(newID()); err == nil {
		t.Fatal("the revoked helper accepted a hint")
	}
	requireGrokLoad(t, store, chat, chat.Owner)
	if lease.Held() {
		t.Fatal("the original owner recovered the old armed helper")
	}
}

func TestReturningOriginalGrokOwnerCannotArmItsOldStartingHelper(t *testing.T) {
	store, chat, lease := listenerWaitingToArm(t)
	other := recoveryOwner(t, chat, "different owner")
	restore := makeListenerDirectoryReadOnly(t, filepath.Dir(cyclePath(store, chat.ID)))
	assertGrokLoadPermissionFailure(t, store, chat, &other)
	requireGrokOwner(t, store, chat, nil)
	restore()
	requireGrokLoad(t, store, chat, chat.Owner)
	if err := lease.Arm(listenSocket(t)); err == nil {
		t.Fatal("the original owner recovered the old starting helper")
	}
}

func TestGrokOwnerRoundTripRevokesAnOutstandingOffer(t *testing.T) {
	store, chat, key := newListenerRegistration(t)
	oldCode := listenerStartCode(t, store, chat.ID, key)
	other := recoveryOwner(t, chat, "different owner")
	requireGrokLoad(t, store, chat, &other)
	requireGrokLoad(t, store, chat, chat.Owner)
	assertGrokCodeRefused(t, store, chat, oldCode)
	newCode := listenerStartCode(t, store, chat.ID, key)
	lease, err := store.AcquireListenerLeaseByNonce("grok", chat.NativeID, newCode)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close(nil)
}

func TestInterruptedGrokOwnerTransferRetainsTheFence(t *testing.T) {
	for _, owner := range []string{"same owner", "different owner"} {
		t.Run(owner, func(t *testing.T) {
			for _, directory := range []string{listenOffersDir, listenerCyclesDir, "sessions"} {
				t.Run(directory, func(t *testing.T) { checkInterruptedGrokTransfer(t, owner, directory) })
			}
		})
	}
}

func checkInterruptedGrokTransfer(t *testing.T, owner, directory string) {
	t.Helper()
	store, chat, key := newListenerRegistration(t)
	oldCode := listenerStartCode(t, store, chat.ID, key)
	other := recoveryOwner(t, chat, "different owner")
	// For the last cut, the ownerless write has already committed. Block
	// just the later owner publication, after both removals have succeeded.
	if directory == "sessions" {
		requireGrokLoad(t, store, chat, nil)
	}
	restore := makeListenerDirectoryReadOnly(t, filepath.Join(store.dir, directory))
	assertGrokLoadPermissionFailure(t, store, chat, &other)
	requireGrokOwner(t, store, chat, nil)
	assertGrokCodeRefused(t, store, chat, oldCode)
	restore()

	returning := recoveryOwner(t, chat, owner)
	current := requireGrokLoad(t, store, chat, &returning)
	assertGrokNeedsRepair(t, store, current, key)
	assertGrokCodeRefused(t, store, current, oldCode)
}

func TestAnUnpublishedGrokRecoveryCycleDoesNotSurviveTheNextLoad(t *testing.T) {
	for _, owner := range []string{"same owner", "different owner"} {
		t.Run(owner, func(t *testing.T) {
			store, chat, key := newListenerRegistration(t)
			oldCode := listenerStartCode(t, store, chat.ID, key)
			other := recoveryOwner(t, chat, "different owner")
			requireGrokLoad(t, store, chat, nil)
			// Model a stop after the last private-file write and before the
			// verified owner becomes visible. Use the same durable primitives.
			saveUnpublishedGrokCycle(t, store, chat, &other)
			returning := recoveryOwner(t, chat, owner)
			current := requireGrokLoad(t, store, chat, &returning)
			assertGrokNeedsRepair(t, store, current, key)
			assertGrokCodeRefused(t, store, current, oldCode)
		})
	}
}

func saveUnpublishedGrokCycle(t *testing.T, store Store, chat model.Session, owner *model.ProcessRef) {
	t.Helper()
	chat.Owner = owner
	err := store.locked(func() error {
		if err := removeListenerRecord(listenOfferPath(store.dir, chat.ID)); err != nil {
			return err
		}
		if err := removeListenerRecord(cyclePath(store, chat.ID)); err != nil {
			return err
		}
		return saveInitialListenerCycle(store, chat, cyclePolicy(store, chat.Kind))
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestGrokOwnerChangeWithMissingHistoryKeepsNextHookDelivery(t *testing.T) {
	store, chat, key := newListenerRegistration(t)
	if err := os.Remove(cyclePath(store, chat.ID)); err != nil {
		t.Fatal(err)
	}
	other := recoveryOwner(t, chat, "different owner")
	current := requireGrokLoad(t, store, chat, &other)
	assertGrokNeedsRepair(t, store, current, key)
	assertGrokNextHookDelivery(t, store, current, key)
}

func requireGrokLoad(t *testing.T, store Store, chat model.Session, owner *model.ProcessRef) model.Session {
	t.Helper()
	loaded, err := loadListenerRegistration(store, chat, owner)
	if err != nil {
		t.Fatal(err)
	}
	current := requireGrokOwner(t, store, chat, owner)
	if loaded.Generation != current.Generation {
		t.Fatal("returned load generation differs from publication")
	}
	return current
}

func requireGrokOwner(t *testing.T, store Store, chat model.Session, owner *model.ProcessRef) model.Session {
	t.Helper()
	current := mustSession(t, store, chat.ID)
	if current.Generation != chat.Generation || current.KeyHash != chat.KeyHash {
		t.Fatal("the load changed the registration or its credential")
	}
	if owner == nil {
		if current.Owner != nil || current.Listener != nil || listeners(store).listenerStatus(current) == model.ListenerRunning {
			t.Fatal("the ownerless session reported an active owner or listener")
		}
	} else if !isOwnerProcess(current.Owner, owner) {
		t.Fatal("the load did not publish the expected owner")
	}
	return current
}

func recoveryOwner(t *testing.T, chat model.Session, owner string) model.ProcessRef {
	t.Helper()
	if owner == "same owner" {
		return *chat.Owner
	}
	other, err := procwatch.Read(os.Getppid())
	if err != nil {
		t.Skipf("cannot read the other live process: %v", err)
	}
	return model.ProcessRef{PID: other.PID, Start: other.Start, Role: "client"}
}

func assertGrokLoadPermissionFailure(t *testing.T, store Store, chat model.Session, owner *model.ProcessRef) {
	t.Helper()
	if _, err := loadListenerRegistration(store, chat, owner); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected the load to stop at the storage fault: %v", err)
	}
}

func makeListenerDirectoryReadOnly(t *testing.T, path string) func() {
	t.Helper()
	if err := os.Chmod(path, 0500); err != nil {
		t.Fatal(err)
	}
	restore := func() {
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(restore)
	return restore
}

func assertGrokCodeRefused(t *testing.T, store Store, chat model.Session, code string) {
	t.Helper()
	if lease, err := store.AcquireListenerLeaseByNonce("grok", chat.NativeID, code); err == nil {
		lease.Close(nil)
		t.Fatal("the old start code gave a listener lease")
	}
}

func assertGrokNeedsRepair(t *testing.T, store Store, chat model.Session, key string) {
	t.Helper()
	assertListenerRecordsRevoked(t, store, chat.ID)
	if chat.Listener != nil || listeners(store).listenerStatus(chat) == model.ListenerRunning {
		t.Fatal("the recovered session reported idle wake without a helper")
	}
	if _, err := store.IssueListenNonce(chat.ID, key); err == nil {
		t.Fatal("the recovered session issued a start code before typed repair")
	}
}

func assertGrokNextHookDelivery(t *testing.T, store Store, chat model.Session, chatKey string) {
	t.Helper()
	peer, key := register(t, store, "codex")
	service := Service{Store: store}
	if err := service.ObserveActivity(chat.ID, chatKey); err != nil {
		t.Fatal("exact activity did not restore admission after owner transfer", err)
	}
	body := "delivery without a wake helper"
	message, err := service.Send(t.Context(), SendRequest{Actor: peer.ID, Capability: key, To: chat.ID, MessageID: newID(), Body: body})
	if err != nil || !message.WaitsForHook() {
		t.Fatalf("next-hook message was not queued: %v", err)
	}
	event := agent.HookInput{Event: "PostToolUse", Native: []byte(`{"tool_name":"read_file"}`)}
	if out := runGrokRecoveryHook(t, store, chat, event); strings.Count(out, body) != 1 {
		t.Fatal("the next Grok hook did not receive the waiting message once")
	}
	if out := runGrokRecoveryHook(t, store, chat, event); strings.Contains(out, body) {
		t.Fatal("a later Grok hook repeated the message")
	}
}

func repairGrokListener(t *testing.T, store Store, chat model.Session) model.Session {
	t.Helper()
	runGrokRecoveryHook(t, store, chat, agent.HookInput{Event: "UserPromptSubmit", Prompt: "/zalki-connect"})
	out := runGrokRecoveryHook(t, store, chat, agent.HookInput{Event: "PostToolUse", Native: []byte(`{"tool_name":"zalki__connect"}`)})
	code := regexp.MustCompile(`grok-listen ([0-9a-f-]{36})\b`).FindStringSubmatch(out)
	if len(code) != 2 {
		t.Fatal("typed recovery did not provide a new start code")
	}
	lease, err := store.AcquireListenerLeaseByNonce("grok", chat.NativeID, code[1])
	if err != nil {
		t.Fatal(err)
	}
	lease.Close(nil)
	return mustSession(t, store, chat.ID)
}

func runGrokRecoveryHook(t *testing.T, store Store, chat model.Session, event agent.HookInput) string {
	t.Helper()
	host := hookRuntime{store: store, actor: chat.ID, kind: chat.Kind, event: event.Event, generation: chat.Generation, generationBound: true}
	var output bytes.Buffer
	if _, err := grok.New().HandleHook(host, event, chat.ID, &output); err != nil {
		t.Fatal(err)
	}
	return output.String()
}
