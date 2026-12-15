package bus

import (
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestLiveCallProofIsSharedByStoreCopiesAndRelease(t *testing.T) {
	store := callStore(t)
	copied := store.With()
	session := codexSession(t, store)
	if err := calls(store).record(session.ID, "shared-call", false); err != nil {
		t.Fatal(err)
	}
	grant, attested, err := calls(copied).attest(codexMeta("shared-call", session))
	if err != nil || !attested {
		t.Fatalf("attested %v, err %v", attested, err)
	}
	defer grant.Release()
	for _, current := range []Store{store, copied} {
		if _, err := current.authenticate(session.ID, grant.Proof); err != nil {
			t.Fatalf("a Store copy must recognize the running call: %v", err)
		}
	}
	grant.Release()
	grant.Release()
	for _, current := range []Store{store, copied} {
		if _, err := current.authenticate(session.ID, grant.Proof); model.ErrorCodeOf(err) != model.CodeUnauthorized {
			t.Fatalf("a released call must fail in every copy: %v", err)
		}
	}
}

func TestSeparateStoreConstructorsDoNotShareLiveProofs(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	if err := calls(store).record(session.ID, "isolated-call", false); err != nil {
		t.Fatal(err)
	}
	grant, attested, err := calls(store).attest(codexMeta("isolated-call", session))
	if err != nil || !attested {
		t.Fatalf("attested %v, err %v", attested, err)
	}
	defer grant.Release()
	other, err := NewStore(store.dir, store.registry, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, independent := range []Store{other, StoreAt(store.dir, WithRegistry(store.registry))} {
		if _, err := independent.authenticate(session.ID, grant.Proof); model.ErrorCodeOf(err) != model.CodeUnauthorized {
			t.Fatalf("a separately constructed Store must not recognize another live table: %v", err)
		}
	}
	if _, err := store.authenticate(session.ID, grant.Proof); err != nil {
		t.Fatalf("the original call must remain live: %v", err)
	}
}

type copiedCallSource struct{ stubCodexAdapter }

func (copiedCallSource) CallSource() agent.CallSource {
	return agent.CallSource{CallKey: "copy/callId", SessionKey: "copy/threadId"}
}

func TestCallIdentityViewUsesCurrentStoreRegistry(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	registry, err := agent.NewRegistry(copiedCallSource{})
	if err != nil {
		t.Fatal(err)
	}
	configured := store.With(WithRegistry(registry))
	if err := calls(configured).record(session.ID, "configured-call", false); err != nil {
		t.Fatal(err)
	}
	meta := map[string]any{"copy/callId": "configured-call", "copy/threadId": nativeOf(session)}
	if _, attested, err := calls(store).attest(meta); attested || err != nil {
		t.Fatalf("the original registry must remain unchanged: attested %v, err %v", attested, err)
	}
	grant, attested, err := calls(configured).attest(meta)
	if err != nil || !attested || grant.Actor != session.ID {
		t.Fatalf("the copy must use its own source: actor %q, attested %v, err %v", grant.Actor, attested, err)
	}
	defer grant.Release()
	if _, err := store.authenticate(session.ID, grant.Proof); err != nil {
		t.Fatalf("different options must not separate the shared live table: %v", err)
	}
}
