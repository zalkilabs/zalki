package agent_test

import (
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
)

type callSourceAdapter struct {
	plainAdapter
	source agent.CallSource
}

func (a callSourceAdapter) CallSource() agent.CallSource { return a.source }

func callSourceOf(kind string, source agent.CallSource) agent.Adapter {
	return callSourceAdapter{plainAdapter{agent.AdapterDescriptor{Kind: kind, Label: strings.ToUpper(kind)}}, source}
}

func TestACallSourceIsChecked(t *testing.T) {
	tests := []struct {
		name   string
		source agent.CallSource
		want   string
	}{
		{"call key only", agent.CallSource{CallKey: "callId"}, ""},
		{"call key and session key", agent.CallSource{CallKey: "callId", SessionKey: "threadId"}, ""},
		{"no call key", agent.CallSource{}, "call source key: is empty"},
		{"call key too long", agent.CallSource{CallKey: strings.Repeat("k", 129)}, "is longer than 128 bytes"},
		{"the progress key", agent.CallSource{CallKey: "progressToken"}, "protocol's progress key"},
		{"a control character", agent.CallSource{CallKey: "call\nId"}, "not printable ASCII"},
		{"a non-ASCII character", agent.CallSource{CallKey: "callÏd"}, "not printable ASCII"},
		{"a bad session key", agent.CallSource{CallKey: "callId", SessionKey: "thread Id\t"}, "call source session key"},
		{"one key for both", agent.CallSource{CallKey: "callId", SessionKey: "callId"}, "one key for the call and the session"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := agent.NewRegistry(callSourceOf("tester", test.source))
			if test.want == "" {
				if err != nil {
					t.Fatalf("a good call source was refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}

func TestTwoAdaptersCannotShareACallKey(t *testing.T) {
	_, err := agent.NewRegistry(callSourceOf("one", agent.CallSource{CallKey: "callId"}), callSourceOf("two", agent.CallSource{CallKey: "callId"}))
	if err == nil || !strings.Contains(err.Error(), "one and two declare the same call key") {
		t.Fatalf("got %v", err)
	}
}

func TestACallSourceListIsSortedByKind(t *testing.T) {
	registry, err := agent.NewRegistry(callSourceOf("zeta", agent.CallSource{CallKey: "z"}), plainAdapter{agent.AdapterDescriptor{Kind: "plain", Label: "Plain"}}, callSourceOf("alpha", agent.CallSource{CallKey: "a"}))
	if err != nil {
		t.Fatal(err)
	}
	sources := registry.CallSources()
	if len(sources) != 2 || sources[0].Kind != "alpha" || sources[1].Kind != "zeta" || sources[0].CallKey != "a" {
		t.Fatalf("sources %+v", sources)
	}
	if (*agent.Registry)(nil).CallSources() != nil {
		t.Fatal("a nil registry has sources")
	}
}
