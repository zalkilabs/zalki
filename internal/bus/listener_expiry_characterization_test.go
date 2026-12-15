package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// This characterizes the current expiry cut; it does not renew or repair it
// before checking both the helper refusal and the following ordinary hooks.
func TestExpiredGrokStartKeepsExistingCycleAndDelivery(t *testing.T) {
	store, chat, key := newListenerRegistration(t)
	service := Service{Store: store}
	// Establish a reachable fixture before issuing the command. No external
	// activity is performed after expiry to mask the state left by the helper.
	if err := service.ObserveActivity(chat.ID, key); err != nil {
		t.Fatal(err)
	}
	code := listenerStartCode(t, store, chat.ID, key)
	cycle := boundListenerCycle(store, chat)
	var state struct {
		Phase string `json:"phase"`
	}
	if err := json.Unmarshal(cycle.State, &state); err != nil || state.Phase != "code_issued" || cycle.LeaseID != "" {
		t.Fatal("the fixture must have an issued but unredeemed command")
	}
	cycleBytes, err := os.ReadFile(cyclePath(store, chat.ID))
	if err != nil {
		t.Fatal(err)
	}
	assertExpiredCut := func() {
		t.Helper()
		if raw, err := os.ReadFile(cyclePath(store, chat.ID)); err != nil || !bytes.Equal(raw, cycleBytes) {
			t.Fatal("the refused start or an ordinary hook changed the cycle file", err)
		}
		if _, err := os.Lstat(listenOfferPath(store.dir, chat.ID)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("the expired offer was not absent after rejection or an ordinary hook", err)
		}
	}
	offer, err := peekListenOffer(store, chat.ID)
	if err != nil {
		t.Fatal(err)
	}
	offer.ExpiresAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	plantOffer(t, store, chat.ID, offer)
	checkExpiredGrokHelperRefusal(t, store, chat, code)
	assertExpiredCut()
	current := mustSession(t, store, chat.ID)
	if current.Listener != nil || boundListenerCycle(store, current).LeaseID != "" || !bytes.Equal(boundListenerCycle(store, current).State, cycle.State) {
		t.Fatal("the expired start changed the issued cycle or left a listener")
	}
	requireNoLiveListenerProofs(t, store)
	checkExpiredGrokOrdinaryHooks(t, service, current, assertExpiredCut)
	// Only after the unchanged refusal/no-offer behavior is proven, check the
	// separate public typed-repair path still permits a new helper.
	repairGrokListener(t, store, current)
}

func checkExpiredGrokHelperRefusal(t *testing.T, store Store, chat model.Session, code string) {
	t.Helper()
	var acquireErr error
	var output bytes.Buffer
	acquire := func(native, nonce string) (agent.ListenerHandle, error) {
		lease, err := listeners(store).acquireByNonce("grok", native, nonce)
		acquireErr = err
		if lease != nil {
			lease.Close(nil)
		}
		if err == nil {
			return nil, errors.New("expired offer unexpectedly acquired a lease")
		}
		return nil, err
	}
	err := grok.New().Listen(t.Context(), acquire, chat.NativeID, code, &output)
	if acquireErr == nil || !errors.Is(err, acquireErr) || model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("the helper did not reach the expired-offer refusal: %v", err)
	}
	if acquireErr.Error() != "unauthorized: the offer to start the listener has expired; the chat offers it again at its next hook" {
		t.Fatalf("underlying expiry text changed: %v", acquireErr)
	}
	if output.String() != "Zalki refused to listen: the start code is wrong, was used or has expired.\n" {
		t.Fatalf("helper refusal changed: %q", output.String())
	}
}

func checkExpiredGrokOrdinaryHooks(t *testing.T, service Service, current model.Session, assertExpiredCut func()) {
	t.Helper()
	store := service.Store
	event := agent.HookInput{Event: "PostToolUse", Native: []byte(`{"tool_name":"read_file"}`)}
	if out := runGrokRecoveryHook(t, store, current, event); out != "" {
		t.Fatalf("the expired command unexpectedly released an automatic offer: %q", out)
	}
	assertExpiredCut()
	peer, peerKey := register(t, store, "codex")
	message, err := service.Send(t.Context(), SendRequest{Actor: peer.ID, Capability: peerKey, To: current.ID, MessageID: newID(), Body: "ordinary delivery after an expired helper"})
	if err != nil || !message.WaitsForHook() {
		t.Fatalf("the expired helper blocked ordinary queuing: %v", err)
	}
	if out := runGrokRecoveryHook(t, store, current, event); strings.Count(out, "[zalki message "+message.ID+"]") != 1 || strings.Contains(out, "`listen`") || strings.Contains(out, "grok-listen") {
		t.Fatal("the next hook lost/repeated the message or offered setup")
	}
	assertExpiredCut()
	if out := runGrokRecoveryHook(t, store, current, event); out != "" {
		t.Fatal("a later ordinary hook repeated a message or offered setup")
	}
	assertExpiredCut()
}
