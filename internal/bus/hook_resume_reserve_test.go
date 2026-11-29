package bus

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

type resumePluginCursor struct{ stubCursorAdapter }

func (resumePluginCursor) RegisterHook(v agent.HookInput) (agent.HookRegistration, error) {
	return agent.HookRegistration{PreserveUnlessLive: v.Source == "resume"}, nil
}

// The plugin text of a start reserves space for the notice only when the start made
// a NEW registration. A resume that kept the registration (its earlier process is
// gone) is like a compaction: no reservation. A start that replaced it reserves.
func TestSessionPluginStartupReservesOnlyForANewRegistration(t *testing.T) {
	for source, wantReserve := range map[string]bool{"resume": false, "startup": true} {
		t.Run(source, func(t *testing.T) {
			s := fixtureStore(t)
			var err error
			s.registry, err = agent.NewRegistry(resumePluginCursor{})
			if err != nil {
				t.Fatal(err)
			}
			current, _ := register(t, s, "cursor")
			var got []bool
			service := Service{Store: s, PluginStartup: func(_ JournalView, _ string, _ model.Session, reserve bool, _ func(string) (bool, error)) (string, error) {
				got = append(got, reserve)
				return "Plugins with access to this session: none.", nil
			}}
			input := `{"session_id":"` + current.NativeID + `","cwd":"/workspace","hook_event_name":"sessionStart","source":"` + source + `"}`
			var out bytes.Buffer
			if err := service.Hook(t.Context(), "cursor", strings.NewReader(input), &out); err != nil {
				t.Fatal(err)
			}
			after, err := s.session(current.ID)
			if err != nil {
				t.Fatal(err)
			}
			kept := after.Generation == current.Generation
			if kept == wantReserve {
				t.Fatalf("source %q: registration kept %v", source, kept)
			}
			if len(got) != 1 || got[0] != wantReserve {
				t.Fatalf("source %q: reserve flags %v, want [%v]", source, got, wantReserve)
			}
		})
	}
}
