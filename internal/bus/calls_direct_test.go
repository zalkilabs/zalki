package bus

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// A test client that names the chat and not the call, like a client without a
// hook before a tool call.
type callDirectStub struct{ stubCursorAdapter }

func (callDirectStub) CallSource() agent.CallSource {
	return agent.CallSource{Direct: true, SessionKey: "client/chat_id", MissingRecordHint: "Restart the client"}
}

func directStore(t *testing.T) Store {
	t.Helper()
	registry, err := agent.NewRegistry(callCodexStub{}, callClaudeStub{}, callDirectStub{})
	if err != nil {
		t.Fatal(err)
	}
	return StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(registry))
}

func directSession(t *testing.T, store Store) model.Session {
	t.Helper()
	session, _, err := store.Register("cursor", newID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestAClientThatNamesTheChatIsIdentifiedByItsChatID(t *testing.T) {
	store := directStore(t)
	session := directSession(t, store)
	meta := map[string]any{"client/chat_id": nativeOf(session)}
	grant, attested, err := calls(store).attest(meta)
	if err != nil || !attested || grant.Actor != session.ID {
		t.Fatalf("grant %+v attested %v err %v", grant, attested, err)
	}
	if _, err := store.authenticate(session.ID, grant.Proof); err != nil {
		t.Fatalf("the running call must prove its chat: %v", err)
	}
	// The same chat id works for the next call too: there is no record to spend.
	again, _, err := calls(store).attest(meta)
	if err != nil {
		t.Fatalf("a second call of the chat: %v", err)
	}
	again.Release()
	grant.Release()
	if _, err := store.authenticate(session.ID, grant.Proof); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a proof must end with its call: %v", err)
	}
}

func TestACallOfAChatThatIsNotRegisteredIsRefusedWithTheHint(t *testing.T) {
	store := directStore(t)
	_, attested, err := calls(store).attest(map[string]any{"client/chat_id": newID()})
	if !attested || model.ErrorCodeOf(err) != model.CodeUnauthorized || !strings.Contains(err.Error(), "does not know this chat") || !strings.Contains(err.Error(), "Restart the client") {
		t.Fatalf("attested %v err %v", attested, err)
	}
	if strings.Contains(err.Error(), "SessionStart") || strings.Contains(err.Error(), "capability") {
		t.Fatalf("the text asks for a capability: %v", err)
	}
}

func TestAChatIdThatCannotBeUsedIsRefused(t *testing.T) {
	store := directStore(t)
	for _, id := range []string{strings.Repeat("a", 1025), "a\x00b", "a\nb"} {
		_, attested, err := calls(store).attest(map[string]any{"client/chat_id": id})
		if !attested || model.ErrorCodeOf(err) != model.CodeUnauthorized {
			t.Fatalf("chat id %q: attested %v err %v", id, attested, err)
		}
	}
	for _, meta := range []map[string]any{nil, {}, {"client/chat_id": ""}, {"client/chat_id": 7}} {
		if _, attested, err := calls(store).attest(meta); attested || err != nil {
			t.Fatalf("meta %v: attested %v err %v", meta, attested, err)
		}
	}
}

func TestAProofOfAChatEndsWhenTheChatRegistersAgainOrIsRetired(t *testing.T) {
	store := directStore(t)
	session := directSession(t, store)
	meta := map[string]any{"client/chat_id": nativeOf(session)}
	grant, _, err := calls(store).attest(meta)
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Release()
	if _, _, err := store.Register("cursor", nativeOf(session), "/workspace", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.authenticate(session.ID, grant.Proof); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a proof of an older registration was accepted: %v", err)
	}
	fresh, _, err := calls(store).attest(meta)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Release()
	if err := store.Update(session.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.authenticate(session.ID, fresh.Proof); model.ErrorCodeOf(err) != model.CodeUnavailable {
		t.Fatalf("a retired chat accepted a proof: %v", err)
	}
}

func TestACallThatNamesTwoClientsIsRefusedWhenOneNamesTheChat(t *testing.T) {
	store := directStore(t)
	session := directSession(t, store)
	_, attested, err := calls(store).attest(map[string]any{"client/chat_id": nativeOf(session), "claudecode/toolUseId": "x"})
	if !attested || err == nil {
		t.Fatalf("attested %v err %v", attested, err)
	}
}

// A takeover of a chat whose client names its calls gives no key, and it still revokes the lease of the
// running listener and writes the takeover warning (none for a quiet decision), as for any other chat.
func TestATakeoverOfAChatThatNamesItsCallsRevokesTheLeaseAndGivesNoKey(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		store := directStore(t)
		var logged bytes.Buffer
		store.logger = slog.New(slog.NewJSONHandler(&logged, nil))
		session, key, err := store.Register("cursor", newID(), "/workspace", nil)
		if err != nil {
			t.Fatal(err)
		}
		lease := armedLease(t, store, session.ID, key)
		grant, err := claimWith(store, session.ID, takeover(quiet))
		if err != nil || grant.Capability != "" || grant.Actor != session.ID || grant.Instructions == "" {
			t.Fatalf("quiet %v: grant %+v err %v: want the actor and the text, and no capability", quiet, grant, err)
		}
		if lease.Held() {
			t.Fatalf("quiet %v: the lease still holds after the takeover", quiet)
		}
		warnings := strings.Count(logged.String(), `"msg":"identity.listener_taken_over"`)
		if (quiet && warnings != 0) || (!quiet && warnings != 1) {
			t.Fatalf("quiet %v: %d takeover warnings, log %q", quiet, warnings, logged.String())
		}
	}
}
