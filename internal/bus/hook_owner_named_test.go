package bus

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// namedOwnerAdapter is a Cursor-like test adapter whose registration names an owner process. Its
// descriptor lists the name of this test's parent process, so the parent-process lookup finds
// that parent: a recorded owner is then either the named one or the parent, and the test can tell.
type namedOwnerAdapter struct {
	stubCursorAdapter
	owner *model.ProcessRef
	names []string
}

func (a namedOwnerAdapter) Descriptor() agent.AdapterDescriptor {
	d := a.stubCursorAdapter.Descriptor()
	d.ProcessNames = a.names
	return d
}

func (a namedOwnerAdapter) RegisterHook(agent.HookInput) (agent.HookRegistration, error) {
	return agent.HookRegistration{Owner: a.owner}, nil
}

// untrackedOwnerAdapter names an owner but declares that it does not track its own process.
type untrackedOwnerAdapter struct{ namedOwnerAdapter }

func (untrackedOwnerAdapter) TracksOwnProcess() bool { return false }

func (untrackedOwnerAdapter) Liveness(agent.LivenessView, agent.LivenessProbes) model.Liveness {
	return model.LivenessUnknown
}

func startWithNamedOwner(t *testing.T, owner *model.ProcessRef) model.Session {
	t.Helper()
	parent, err := procwatch.Read(os.Getppid())
	if err != nil {
		t.Skip("the parent process cannot be read here")
	}
	return startWithAdapter(t, namedOwnerAdapter{owner: owner, names: []string{parent.Name}})
}

func startWithAdapter(t *testing.T, adapter agent.Adapter) model.Session {
	t.Helper()
	s := fixtureStore(t)
	var err error
	s.registry, err = agent.NewRegistry(adapter)
	if err != nil {
		t.Fatal(err)
	}
	const native = "00000000-0000-4000-8000-0000000000a1"
	input := `{"session_id":"` + native + `","cwd":"/workspace","hook_event_name":"sessionStart","source":"startup"}`
	if err := (&Service{Store: s}).Hook(t.Context(), "cursor", strings.NewReader(input), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	got, err := s.session("cursor:" + native)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestANamedOwnerIsRecordedInsteadOfTheParentLookup(t *testing.T) {
	self, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Skip("this process cannot be read here")
	}
	got := startWithNamedOwner(t, &model.ProcessRef{PID: self.PID, Start: self.Start, Role: "ignored"})
	if got.Owner == nil || got.Owner.PID != os.Getpid() || got.Owner.Start != self.Start || got.Owner.Role != "client" {
		t.Fatalf("the named owner must be recorded, with the role of the client: %+v", got.Owner)
	}
}

func TestWithoutANamedOwnerTheParentLookupStaysAsItWas(t *testing.T) {
	got := startWithNamedOwner(t, nil)
	if got.Owner == nil || got.Owner.PID != os.Getppid() {
		t.Fatalf("an adapter that names no owner keeps the parent-process lookup: %+v", got.Owner)
	}
}

func TestANamedOwnerThatFailsTheCheckIsTreatedAsNoOwner(t *testing.T) {
	self, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Skip("this process cannot be read here")
	}
	for name, owner := range map[string]*model.ProcessRef{
		"a start fingerprint of another incarnation": {PID: self.PID, Start: self.Start + "x"},
		"no start fingerprint":                       {PID: self.PID},
		"pid one":                                    {PID: 1, Start: self.Start},
		"a pid that does not exist":                  {PID: 2147483000, Start: self.Start},
		"a negative pid":                             {PID: -3, Start: self.Start},
	} {
		t.Run(name, func(t *testing.T) {
			got := startWithNamedOwner(t, owner)
			// As if no owner was named: the usual parent-process lookup decides.
			if got.Owner == nil || got.Owner.PID != os.Getppid() {
				t.Fatalf("the refused owner was recorded or the lookup was skipped: %+v", got.Owner)
			}
		})
	}
}

func TestANamedOwnerOfAnAdapterThatDoesNotTrackItsProcessIsNotRecorded(t *testing.T) {
	self, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Skip("this process cannot be read here")
	}
	got := startWithAdapter(t, untrackedOwnerAdapter{namedOwnerAdapter{owner: &model.ProcessRef{PID: self.PID, Start: self.Start}}})
	if got.Owner != nil {
		t.Fatalf("a stored owner on an adapter that tracks none makes the session invalid: %+v", got.Owner)
	}
}
