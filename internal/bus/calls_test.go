package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// Test clients that name their tool calls.
type callCodexStub struct{ stubCodexAdapter }

func (callCodexStub) CallSource() agent.CallSource {
	return agent.CallSource{CallKey: "callId", SessionKey: "threadId"}
}

type callClaudeStub struct{ stubClaudeAdapter }

func (callClaudeStub) CallSource() agent.CallSource {
	return agent.CallSource{CallKey: "claudecode/toolUseId"}
}

func callStore(t *testing.T) Store {
	t.Helper()
	registry, err := agent.NewRegistry(callCodexStub{}, callClaudeStub{}, stubCursorAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	return StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(registry))
}

func nativeOf(session model.Session) string { return strings.SplitN(session.ID, ":", 2)[1] }

func codexMeta(callID string, session model.Session) map[string]any {
	return map[string]any{"callId": callID, "threadId": nativeOf(session)}
}

func codexSession(t *testing.T, store Store) model.Session {
	t.Helper()
	session, _, err := store.Register("codex", newID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestAHookRecordGivesOneCallAProofThatEndsWithTheCall(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	if err := calls(store).record(session.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	grant, attested, err := calls(store).attest(codexMeta("call-1", session))
	if err != nil || !attested || grant.Actor != session.ID {
		t.Fatalf("grant %+v attested %v err %v", grant, attested, err)
	}
	if _, err := store.authenticate(session.ID, grant.Proof); err != nil {
		t.Fatalf("the running call must prove its session: %v", err)
	}
	grant.Release()
	if _, err := store.authenticate(session.ID, grant.Proof); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a proof must end with its call: %v", err)
	}
}

func TestACallProofIsForItsOwnSessionOnly(t *testing.T) {
	store := callStore(t)
	first, other := codexSession(t, store), codexSession(t, store)
	if err := calls(store).record(first.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	grant, _, err := calls(store).attest(codexMeta("call-1", first))
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Release()
	if _, err := store.authenticate(other.ID, grant.Proof); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("another session accepted the proof: %v", err)
	}
}

func TestACallRecordCanBeReadOnce(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	if err := calls(store).record(session.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	grant, _, err := calls(store).attest(codexMeta("call-1", session))
	if err != nil {
		t.Fatal(err)
	}
	grant.Release()
	if _, attested, err := calls(store).attest(codexMeta("call-1", session)); !attested || err == nil {
		t.Fatalf("a replay must be refused: attested %v err %v", attested, err)
	}
}

func TestACallWithoutARecordIsRefusedAndNeverFallsBack(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	_, attested, err := calls(store).attest(codexMeta("call-none", session))
	if !attested || model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("attested %v err %v", attested, err)
	}
	if strings.Contains(err.Error(), "call-none") {
		t.Fatalf("the error shows the call id: %v", err)
	}
}

func TestACallWithNoDeclaredKeyIsNotAttested(t *testing.T) {
	store := callStore(t)
	for _, meta := range []map[string]any{nil, {}, {"progressToken": 7}, {"threadId": "x"}, {"callId": 5}, {"callId": ""}} {
		if _, attested, err := calls(store).attest(meta); attested || err != nil {
			t.Fatalf("meta %v: attested %v err %v", meta, attested, err)
		}
	}
}

func TestTwoClientKeysInOneCallAreRefused(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	claude, _ := register(t, store, "claude")
	for id, actor := range map[string]string{"a": session.ID, "b": claude.ID} {
		if err := calls(store).record(actor, id, false); err != nil {
			t.Fatal(err)
		}
	}
	meta := codexMeta("a", session)
	meta["claudecode/toolUseId"] = "b"
	grant, attested, err := calls(store).attest(meta)
	if !attested || err == nil || grant.Proof != "" {
		t.Fatalf("a call with two client keys was accepted: attested %v err %v", attested, err)
	}
}

func TestAnExpiredRecordIsRefused(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	old := `{"actor":"` + session.ID + `","generation":"` + session.Generation + `","expires_at":"2020-01-01T00:00:00Z"}` + "\n"
	writeCall(t, store, "call-1", old)
	if _, _, err := calls(store).attest(codexMeta("call-1", session)); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("an expired record was accepted: %v", err)
	}
}

func TestARecordWithAnUnknownFieldIsRefused(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	soon := time.Now().Add(callTTL / 2).UTC().Format(time.RFC3339Nano)
	valid := `{"actor":"` + session.ID + `","generation":"` + session.Generation + `","expires_at":"` + soon + `"`
	writeCall(t, store, "good", valid+"}\n")
	grant, _, err := calls(store).attest(codexMeta("good", session))
	if err != nil {
		t.Fatalf("the control record was refused: %v", err)
	}
	grant.Release()
	writeCall(t, store, "call-1", valid+`,"schema":1}`+"\n")
	if _, _, err := calls(store).attest(codexMeta("call-1", session)); err == nil {
		t.Fatal("a record with an unknown field was accepted")
	}
}

func TestARecordFromAnOlderRegistrationIsRefused(t *testing.T) {
	store := callStore(t)
	first := codexSession(t, store)
	if err := calls(store).record(first.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	// The same chat registers again (resume): it has a new generation.
	again, _, err := store.Register("codex", nativeOf(first), "/workspace", nil)
	if err != nil || again.Generation == first.Generation {
		t.Fatalf("register again: %v", err)
	}
	if _, _, err := calls(store).attest(codexMeta("call-1", first)); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a record of an old generation was accepted: %v", err)
	}
}

func TestTheClientsChatMustMatchTheRecord(t *testing.T) {
	store := callStore(t)
	session, other := codexSession(t, store), codexSession(t, store)
	if err := calls(store).record(session.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := calls(store).attest(codexMeta("call-1", other)); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a call from another chat was accepted: %v", err)
	}
}

func TestARecordOfAnotherClientIsRefused(t *testing.T) {
	store := callStore(t)
	claude, _ := register(t, store, "claude")
	if err := calls(store).record(claude.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := calls(store).attest(map[string]any{"callId": "call-1", "threadId": nativeOf(claude)}); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a Claude record was accepted for a Codex call: %v", err)
	}
}

func TestTheHookCannotRecordForAnEndedOrUnknownSession(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	if err := calls(store).record("codex:"+newID(), "call-1", false); err == nil {
		t.Fatal("recorded a call for an unknown session")
	}
	for _, id := range []string{"", strings.Repeat("a", maxCallIDBytes+1), "a\nb", "a\x7fb"} {
		if err := calls(store).record(session.ID, id, false); err == nil {
			t.Fatalf("accepted call id %q", id)
		}
		if _, attested, err := calls(store).attest(codexMeta(id, session)); err == nil && attested {
			t.Fatalf("attested call id %q", id)
		}
	}
	if err := calls(store).record(session.ID, strings.Repeat("a", maxCallIDBytes), false); err != nil {
		t.Fatalf("refused the longest call id: %v", err)
	}
	if err := store.Update(session.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if err := calls(store).record(session.ID, "call-2", false); err == nil {
		t.Fatal("recorded a call for a retired session")
	}
}

func TestACallProofIsRefusedForAnEndedSession(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	if err := calls(store).record(session.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	grant, _, err := calls(store).attest(codexMeta("call-1", session))
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Release()
	if err := store.Update(session.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.authenticate(session.ID, grant.Proof); model.ErrorCodeOf(err) != model.CodeUnavailable {
		t.Fatalf("a retired session accepted a proof: %v", err)
	}
}

func TestASessionWithoutACapabilityHashProvesNothingByCapability(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	session.KeyHash = ""
	if err := store.saveSession(session); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"", "x", CallProofPrefix + "x"} {
		if _, err := store.authenticate(session.ID, key); model.ErrorCodeOf(err) != model.CodeUnauthorized {
			t.Fatalf("key %q: %v", key, err)
		}
	}
}

func TestTheCapabilityStillWorksForAClientWithoutCallIDs(t *testing.T) {
	store := callStore(t)
	session, key, err := store.Register("cursor", newID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.authenticate(session.ID, key); err != nil {
		t.Fatal(err)
	}
}

func TestCallRecordsStayUnderTheLimitAndOldOnesGo(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	dir := filepath.Join(store.dir, callsDir)
	for i := range 3 {
		if err := calls(store).record(session.ID, "old-"+string(rune('a'+i)), false); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-callTTL - time.Minute)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if err := os.Chtimes(filepath.Join(dir, entry.Name()), past, past); err != nil {
			t.Fatal(err)
		}
	}
	for i := range maxCallFiles + 10 {
		if err := calls(store).record(session.ID, "new-"+string(rune('A'+i%26))+string(rune('a'+i/26)), false); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > maxCallFiles {
		t.Fatalf("%d records, err %v", len(entries), err)
	}
	if _, _, err := calls(store).attest(codexMeta("old-a", session)); err == nil {
		t.Fatal("an expired record was still there")
	}
}

func TestACallRecordHasNoCallIDAndIsPrivate(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	if err := calls(store).record(session.ID, "toolu-visible-id", false); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(store.dir, callsDir)
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("%d files", len(entries))
	}
	raw, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil || strings.Contains(string(raw), "toolu-visible-id") || strings.Contains(entries[0].Name(), "toolu") {
		t.Fatalf("the call id is in the record or its name: %v", err)
	}
	info, _ := os.Stat(filepath.Join(dir, entries[0].Name()))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}
}

func writeCall(t *testing.T, store Store, callID, text string) {
	t.Helper()
	if err := privateDir(filepath.Join(store.dir, callsDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(callPath(store.dir, callID), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAProofEndsWhenTheSessionRegistersAgain(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	if err := calls(store).record(session.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	grant, _, err := calls(store).attest(codexMeta("call-1", session))
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Release()
	if _, _, err := store.Register("codex", nativeOf(session), "/workspace", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.authenticate(session.ID, grant.Proof); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a proof of an older registration was accepted: %v", err)
	}
}

func TestAProofIsForTheSessionNamedInTheGrant(t *testing.T) {
	grants := newCallGrants()
	proof, release := grants.add(callRecord{Actor: "codex:a", Generation: "g1"})
	defer release()
	for name, session := range map[string]model.Session{
		"the session":        {ID: "codex:a", Generation: "g1"},
		"another session":    {ID: "codex:b", Generation: "g1"},
		"another generation": {ID: "codex:a", Generation: "g2"},
	} {
		if got, want := grants.holds(proof, session), name == "the session"; got != want {
			t.Fatalf("%s: holds %v, want %v", name, got, want)
		}
	}
	if grants.holds("x"+proof, model.Session{ID: "codex:a", Generation: "g1"}) || grants.holds("", model.Session{}) {
		t.Fatal("a value that is not a proof was accepted")
	}
}

func TestACallOfAnotherClientIsRefusedWithoutASessionKey(t *testing.T) {
	store := callStore(t)
	codex := codexSession(t, store)
	if err := calls(store).record(codex.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := calls(store).attest(map[string]any{"claudecode/toolUseId": "call-1"}); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a Codex record was accepted for a Claude call: %v", err)
	}
}

func TestAStoreWithoutAProofTableRefusesCalls(t *testing.T) {
	registry, err := agent.NewRegistry(callCodexStub{})
	if err != nil {
		t.Fatal(err)
	}
	store := Store{dir: filepath.Join(t.TempDir(), "state"), registry: registry}
	session := codexSession(t, store)
	if err := calls(store).record(session.ID, "call-1", false); err != nil {
		t.Fatal(err)
	}
	if _, attested, err := calls(store).attest(codexMeta("call-1", session)); !attested || err == nil {
		t.Fatalf("attested %v err %v", attested, err)
	}
}

func TestRecordingACallRemovesExpiredRecordsAndKeepsOtherEntries(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	dir := filepath.Join(store.dir, callsDir)
	for _, id := range []string{"old-1", "old-2"} {
		if err := calls(store).record(session.ID, id, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-callTTL - time.Minute)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if err := os.Chtimes(filepath.Join(dir, entry.Name()), past, past); err != nil {
			t.Fatal(err)
		}
	}
	if err := calls(store).record(session.ID, "new-1", false); err != nil {
		t.Fatal(err)
	}
	entries, _ = os.ReadDir(dir)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if len(names) != 2 {
		t.Fatalf("expected the new record and the folder, got %v", names)
	}
	if _, err := os.Stat(filepath.Join(dir, "folder")); err != nil {
		t.Fatalf("trimming removed something that is not a record: %v", err)
	}
}

func TestARecordLivesNoLongerThanTheTimeToLiveAfterItWasWritten(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	far := `{"actor":"` + session.ID + `","generation":"` + session.Generation + `","expires_at":"2099-01-01T00:00:00Z"}` + "\n"
	writeCall(t, store, "far", far)
	if _, _, err := calls(store).attest(codexMeta("far", session)); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a record with a far expiry was accepted: %v", err)
	}
	soon := time.Now().Add(callTTL).UTC().Format(time.RFC3339Nano)
	writeCall(t, store, "old", `{"actor":"`+session.ID+`","generation":"`+session.Generation+`","expires_at":"`+soon+`"}`+"\n")
	past := time.Now().Add(-callTTL - time.Minute)
	if err := os.Chtimes(callPath(store.dir, "old"), past, past); err != nil {
		t.Fatal(err)
	}
	if _, _, err := calls(store).attest(codexMeta("old", session)); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a record written long ago was accepted: %v", err)
	}
}

func TestTrimmingNeitherCountsNorRemovesFreshTemporaryFiles(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	dir := filepath.Join(store.dir, callsDir)
	if err := privateDir(dir); err != nil {
		t.Fatal(err)
	}
	fresh := []string{".zalki-config-1", "abc.json.taken-1"}
	for _, name := range fresh {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stale := filepath.Join(dir, ".zalki-config-old")
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-callTTL - time.Minute)
	if err := os.Chtimes(stale, past, past); err != nil {
		t.Fatal(err)
	}
	for i := range maxCallFiles {
		if err := calls(store).record(session.ID, "r-"+string(rune('A'+i%26))+string(rune('a'+i/26)), false); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range fresh {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("trimming removed %s: %v", name, err)
		}
	}
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("an old temporary file stayed")
	}
}

func TestAnEndedProofGetsATextThatDoesNotAskForACapability(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	_, err := store.authenticate(session.ID, CallProofPrefix+"gone")
	if err == nil || strings.Contains(err.Error(), "SessionStart") || strings.Contains(err.Error(), "capability") {
		t.Fatalf("the text for an ended call is %v", err)
	}
}

func TestOnlyOneOfManyCallsTakesARecord(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	for round := range 5 {
		callID := "call-race-" + string(rune('a'+round))
		if err := calls(store).record(session.ID, callID, false); err != nil {
			t.Fatal(err)
		}
		const callers = 32
		var wins atomic.Int32
		var group sync.WaitGroup
		start := make(chan struct{})
		for range callers {
			group.Add(1)
			go func() {
				defer group.Done()
				<-start
				grant, _, err := calls(store).attest(codexMeta(callID, session))
				if err == nil {
					wins.Add(1)
					grant.Release()
				}
			}()
		}
		close(start)
		group.Wait()
		if wins.Load() != 1 {
			t.Fatalf("round %d: %d of %d callers took the record", round, wins.Load(), callers)
		}
		entries, err := os.ReadDir(filepath.Join(store.dir, callsDir))
		if err != nil || len(entries) != 0 {
			t.Fatalf("round %d: %d files are left, err %v", round, len(entries), err)
		}
	}
}

// A record that ran out is told apart from a call that left no record: the
// first asks for the same call again, the second says the hook left nothing.
func TestAnExpiredCallRecordSaysSo(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	dir := filepath.Join(store.dir, callsDir)
	if err := privateDir(dir); err != nil {
		t.Fatal(err)
	}
	record := callRecord{Actor: session.ID, Generation: session.Generation, ExpiresAt: time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(callPath(store.dir, "call-old"), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := calls(store).takeCall("call-old", callTTL); model.ErrorCodeOf(err) != model.CodeUnauthorized || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("an expired record: %v", err)
	}
	if _, err := calls(store).takeCall("call-never", callTTL); model.ErrorCodeOf(err) != model.CodeUnauthorized || strings.Contains(err.Error(), "expired") || !strings.Contains(err.Error(), "left no record") {
		t.Fatalf("a call with no record: %v", err)
	}
}
