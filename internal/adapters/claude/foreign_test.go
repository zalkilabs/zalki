package claude

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
)

var allIdentityEnv = []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT"}

// claudeEnv sets exactly the named identity variables (to a plain value) and clears the others.
func claudeEnv(t *testing.T, set ...string) {
	t.Helper()
	for _, name := range allIdentityEnv {
		value := ""
		if slices.Contains(set, name) {
			value = "1"
		}
		t.Setenv(name, value)
	}
}

func inputWithTranscript(path string) agent.HookInput {
	native, _ := json.Marshal(map[string]string{"transcript_path": path})
	return agent.HookInput{Native: native}
}

func TestForeignClientNeedsAnIdentityVariableAndATranscriptPath(t *testing.T) {
	adapter := Adapter{}
	genuine := inputWithTranscript("/fixture/transcript.jsonl")
	for _, name := range allIdentityEnv {
		t.Run("real call with only "+name, func(t *testing.T) {
			claudeEnv(t, name)
			if failed := adapter.ForeignClient(genuine, true); len(failed) != 0 {
				t.Fatalf("a call with %s and a transcript path was called foreign: %v", name, failed)
			}
		})
	}
	// A real SessionEnd call has no messaging socket (probe of Claude Code 2.1.334).
	claudeEnv(t, "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SESSION_ID")
	if failed := adapter.ForeignClient(genuine, true); len(failed) != 0 {
		t.Fatalf("a call without a socket was called foreign: %v", failed)
	}
	cases := []struct {
		name    string
		env     []string
		input   agent.HookInput
		decoded bool
		want    []string
	}{
		{"no variable and no transcript path", nil, agent.HookInput{}, true, []string{"env", "transcript_path"}},
		{"no variable, transcript path present", nil, genuine, true, []string{"env"}},
		{"variables, no transcript path", allIdentityEnv, agent.HookInput{}, true, []string{"transcript_path"}},
		{"variables, empty transcript path", allIdentityEnv, inputWithTranscript(""), true, []string{"transcript_path"}},
		{"variables, native fields not an object", allIdentityEnv, agent.HookInput{Native: json.RawMessage(`[1]`)}, true, []string{"transcript_path"}},
		{"input not decoded: only the environment decides, a real call stays", allIdentityEnv, agent.HookInput{}, false, nil},
		{"input not decoded and no variable", nil, agent.HookInput{}, false, []string{"env"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claudeEnv(t, tc.env...)
			if got := adapter.ForeignClient(tc.input, tc.decoded); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestForeignClientIgnoresTheProjectDirVariableTheOtherClientSets(t *testing.T) {
	claudeEnv(t)
	t.Setenv("CLAUDE_PROJECT_DIR", "/fixture/project")
	t.Setenv("OTHER_CLIENT_SESSION_ID", "00000000-0000-4000-8000-000000000001")
	if failed := (Adapter{}).ForeignClient(inputWithTranscript("/fixture/transcript.jsonl"), true); !slices.Equal(failed, []string{"env"}) {
		t.Fatalf("another client's variables made the call look like Claude: %v", failed)
	}
}

func TestClaudeDeclaresOnlyTheTranscriptPathAsNativeField(t *testing.T) {
	native := (Adapter{}).Descriptor().Native
	if len(native) != 1 || native[0].Key != "transcript_path" || native[0].Kind != agent.NativeString || native[0].Capture != agent.CaptureNone {
		t.Fatalf("the transcript path must be kept, and never recorded: %+v", native)
	}
}

func TestRegisterHookDemandsTheSessionIdWhenTheSocketIsSet(t *testing.T) {
	claudeEnv(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "/fixture/1.sock")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if _, err := (Adapter{}).RegisterHook(agent.HookInput{SessionID: "00000000-0000-4000-8000-000000000001"}); err == nil || err.Error() != "hook session/environment identity missing" {
		t.Fatalf("a socket without a session id variable was accepted: %v", err)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "00000000-0000-4000-8000-000000000002")
	if _, err := (Adapter{}).RegisterHook(agent.HookInput{SessionID: "00000000-0000-4000-8000-000000000001"}); err == nil || err.Error() != "hook session/environment identity mismatch" {
		t.Fatalf("a different session id was accepted: %v", err)
	}
}

func TestRegisterHookWithoutTheSocketKeepsTodaysError(t *testing.T) {
	claudeEnv(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "")
	_, err := (Adapter{}).RegisterHook(agent.HookInput{SessionID: "00000000-0000-4000-8000-000000000001"})
	if err == nil || err.Error() != "expected absolute messaging socket path" {
		t.Fatalf("a real Claude without a socket must keep the old guidance, got %v", err)
	}
}
