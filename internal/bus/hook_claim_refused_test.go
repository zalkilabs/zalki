package bus

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// A policy that refuses a claim leaves the credential as it is, keeps the state it names and
// writes one warning. Nothing else changes.
func TestARefusedClaimKeepsTheCredentialStoresTheStateAndWarns(t *testing.T) {
	store := fixtureStore(t)
	var logged bytes.Buffer
	store.logger = slog.New(slog.NewJSONHandler(&logged, nil))
	to, key := register(t, store, "cursor")
	state := encodedCursorState(CursorListenerState{RecoveryAttempted: true})
	before := sessionBytes(t, store, to.ID)
	grant, err := cursorHost(store, to.ID, "PostToolUse").ClaimRecovery(func(model.SessionView) (agent.RecoveryDecision, error) {
		return agent.RecoveryDecision{Refused: true, AdapterState: state}, nil
	})
	if err != nil || grant.Capability != "" || grant.Instructions != "" {
		t.Fatalf("a refused claim gave something: %+v %v", grant, err)
	}
	if bytes.Equal(before, sessionBytes(t, store, to.ID)) {
		t.Fatal("the state of a refused claim was not stored")
	}
	if _, err := store.authenticate(to.ID, key); err != nil {
		t.Fatal("a refused claim changed the credential", err)
	}
	session, err := store.session(to.ID)
	if err != nil || !cursorState(session).RecoveryAttempted {
		t.Fatalf("stored state: %s %v", session.AdapterState, err)
	}
	if lines := strings.Count(logged.String(), `"msg":"identity.claim_repeated"`); lines != 1 || !strings.Contains(logged.String(), `"level":"WARN"`) {
		t.Fatalf("expected one warning line, got %q", logged.String())
	}
	if strings.Contains(logged.String(), key) {
		t.Fatal("the credential reached the log")
	}
}

func TestARefusedClaimThatIsNotAllowedWritesNothing(t *testing.T) {
	store := fixtureStore(t)
	var logged bytes.Buffer
	store.logger = slog.New(slog.NewJSONHandler(&logged, nil))
	to, _ := register(t, store, "cursor")
	before := sessionBytes(t, store, to.ID)
	refuse := func(model.SessionView) (agent.RecoveryDecision, error) {
		return agent.RecoveryDecision{Refused: true, AdapterState: encodedCursorState(CursorListenerState{RecoveryAttempted: true})}, nil
	}
	for _, event := range []string{"UserPromptSubmit", "SessionStart", "SessionEnd", "PermissionRequest"} {
		if _, err := cursorHost(store, to.ID, event).ClaimRecovery(refuse); model.ErrorCodeOf(err) != model.CodeInvalidTransition {
			t.Fatalf("%s: %v", event, err)
		}
	}
	both := func(model.SessionView) (agent.RecoveryDecision, error) {
		return agent.RecoveryDecision{Recover: true, Refused: true}, nil
	}
	if _, err := cursorHost(store, to.ID, "PostToolUse").ClaimRecovery(both); err == nil {
		t.Fatal("a policy that both recovers and refuses was accepted")
	}
	bad := func(model.SessionView) (agent.RecoveryDecision, error) {
		return agent.RecoveryDecision{Refused: true, AdapterState: json.RawMessage(`{"schema":2}`)}, nil
	}
	if _, err := cursorHost(store, to.ID, "PostToolUse").ClaimRecovery(bad); err == nil {
		t.Fatal("a refused claim stored an invalid state")
	}
	if !bytes.Equal(before, sessionBytes(t, store, to.ID)) || strings.Contains(logged.String(), "identity.claim_repeated") {
		t.Fatal("a rejected refusal wrote the record or the warning line")
	}
}

// A quiet refusal stores its state but writes no warning; a refusal that changes nothing writes no record.
func TestAQuietRefusalWritesNoWarningAndAnUnchangedOneWritesNoRecord(t *testing.T) {
	store := fixtureStore(t)
	var logged bytes.Buffer
	store.logger = slog.New(slog.NewJSONHandler(&logged, nil))
	to, _ := register(t, store, "cursor")
	state := encodedCursorState(CursorListenerState{RecoveryAttempted: true})
	refuse := func(quiet bool) func(model.SessionView) (agent.RecoveryDecision, error) {
		return func(model.SessionView) (agent.RecoveryDecision, error) {
			return agent.RecoveryDecision{Refused: true, Quiet: quiet, AdapterState: state}, nil
		}
	}
	if _, err := cursorHost(store, to.ID, "PostToolUse").ClaimRecovery(refuse(true)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), "identity.claim_repeated") {
		t.Fatal("a quiet refusal wrote a warning")
	}
	if !cursorState(mustSession(t, store, to.ID)).RecoveryAttempted {
		t.Fatal("a quiet refusal did not store its state")
	}
	before := sessionBytes(t, store, to.ID)
	// An old modification time shows whether the record is written again, even with the same bytes.
	path, err := store.sessionPath(to.ID)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	if _, err := cursorHost(store, to.ID, "PostToolUse").ClaimRecovery(refuse(false)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || !info.ModTime().Equal(past) || !bytes.Equal(before, sessionBytes(t, store, to.ID)) {
		t.Fatalf("a refusal that changes nothing wrote the record: %v %v", err, info)
	}
	if strings.Count(logged.String(), "identity.claim_repeated") != 1 {
		t.Fatalf("a refusal that is not quiet warns, even when nothing changed: %q", logged.String())
	}
}

// Two claims at once: exactly one gets a credential, the other is refused or gets nothing, and the one
// credential that was issued is the one that works.
func TestSimultaneousClaimsIssueExactlyOneCredential(t *testing.T) {
	store := fixtureStore(t)
	to, _ := register(t, store, "cursor")
	const claims = 12
	grants := make(chan agent.RecoveryGrant, claims)
	var group sync.WaitGroup
	for range claims {
		group.Add(1)
		go func() {
			defer group.Done()
			grant, err := cursorHost(store, to.ID, "PostToolUse").ClaimRecovery(stubClaimRecovery)
			if err != nil {
				t.Error(err)
				return
			}
			grants <- grant
		}()
	}
	group.Wait()
	close(grants)
	var keys []string
	for grant := range grants {
		if grant.Capability != "" {
			keys = append(keys, grant.Capability)
		}
	}
	if len(keys) != 1 {
		t.Fatalf("%d claims got a credential, want exactly one", len(keys))
	}
	if _, err := store.authenticate(to.ID, keys[0]); err != nil {
		t.Fatal("the credential that was issued does not work", err)
	}
}
