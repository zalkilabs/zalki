package bus

import "testing"

func TestKnownForeignChecksKeepsOnlyTheFixedWords(t *testing.T) {
	cases := map[string][]string{
		"":                    nil,
		"env":                 {"env"},
		"session,not_listed":  {"session", "not_listed", "session"},
		"env,transcript_path": {"env", "transcript_path", "env"},
		"transcript_path":     {"x::set-output name=a::b", "transcript_path", "\nenv=1", "ENV", "env_"},
	}
	for want, names := range cases {
		if got := knownForeignChecks(names); got != want {
			t.Fatalf("%v: got %q, want %q", names, got, want)
		}
	}
}
