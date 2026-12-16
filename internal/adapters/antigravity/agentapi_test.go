package antigravity

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testAddress = "127.0.0.1:41999"
	testToken   = "csrf-secret-value-1234"
)

// fakeAgy writes a stand-in for the agy command. It records its argument words
// and its environment to files and then runs body. The fake gets the exit code
// and the text that the real agy printed in the live checks.
func fakeAgy(t *testing.T, body string) (WakeEnv, string) {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "agy")
	script := "#!/bin/sh\n" +
		"echo x >> \"" + dir + "/calls\"\n" +
		"printf '%s\\n' \"$@\" > \"" + dir + "/argv\"\n" +
		"env | sort > \"" + dir + "/env\"\n" +
		body + "\n"
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// A loaded machine can need more than the real 5 s limit to start a new script.
	previous := agentAPITimeout
	agentAPITimeout = time.Minute
	t.Cleanup(func() { agentAPITimeout = previous })
	return WakeEnv{Exe: exe, ConversationID: "conv-1", Address: testAddress, CSRF: testToken}, dir
}

func callCount(t *testing.T, dir string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "calls"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(raw), "x")
}

func TestTheWakeCallIsTheFixedAgentAPICall(t *testing.T) {
	env, dir := fakeAgy(t, "exit 0")
	if result := sendWake(t.Context(), env); result.kind != callAccepted || result.reason != "" {
		t.Fatalf("result %+v", result)
	}
	argv, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "agentapi\nsend-message\nconv-1\n" + WakeText + "\n"; string(argv) != want {
		t.Fatalf("argv %q, want %q", argv, want)
	}
}

func TestTheWakeCallTimesOut(t *testing.T) {
	const timeout = 300 * time.Millisecond
	previous := agentAPITimeout
	agentAPITimeout = timeout
	t.Cleanup(func() { agentAPITimeout = previous })

	exe := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := time.Now()
	result := sendWake(ctx, WakeEnv{Exe: exe})
	if ctx.Err() != nil {
		t.Fatalf("agentapi call exceeded the watchdog: %v", ctx.Err())
	}
	if elapsed := time.Since(started); elapsed < timeout {
		t.Fatalf("agentapi call returned after %v before its %v timeout", elapsed, timeout)
	}
	if result.kind != callUnknown || result.reason != ReasonUnknown {
		t.Fatalf("timed-out call: got %+v, want unknown result", result)
	}
}

func TestTheWakeCallGetsExactlyTheTwoServerVariables(t *testing.T) {
	t.Setenv("ZALKI_CAPABILITY", "must-not-pass")
	t.Setenv("HOME", "/must/not/pass")
	t.Setenv("PATH", "/usr/bin:/bin")
	env, dir := fakeAgy(t, "exit 0")
	if result := sendWake(t.Context(), env); result.kind != callAccepted {
		t.Fatalf("result %+v", result)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "env"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		name, _, _ := strings.Cut(line, "=")
		// A shell adds its own working-folder variables; they are not ours.
		if name != "PWD" && name != "SHLVL" && name != "_" && name != "OLDPWD" {
			names = append(names, name)
		}
	}
	if got := strings.Join(names, ","); got != "ANTIGRAVITY_CSRF_TOKEN,ANTIGRAVITY_LS_ADDRESS" {
		t.Fatalf("the call got the variables %q", got)
	}
}

// The strings are those that agy 1.5.19 printed in the live checks.
func TestEveryAnswerOfTheServerHasOneFixedMeaning(t *testing.T) {
	for _, test := range []struct {
		name, body string
		kind       callKind
		reason     string
	}{
		{"accepted", "exit 0", callAccepted, ""},
		{"no address", "echo 'ANTIGRAVITY_LS_ADDRESS is not set' >&2; exit 1", callStop, ReasonNoConnection},
		{"no token", "echo 'missing CSRF token' >&2; exit 1", callStop, ReasonNoConnection},
		{"unauthenticated", "echo 'rpc error: Unauthenticated' >&2; exit 1", callStop, ReasonNoConnection},
		{"sandbox", "echo 'listen: operation not permitted' >&2; exit 1", callStop, ReasonSandbox},
		{"refused", "echo 'dial tcp 127.0.0.1:41999: connect: connection refused' >&2; exit 1", callGone, ReasonGone},
		{"other failure", "echo 'something new' >&2; exit 3", callUnknown, ReasonUnknown},
		{"killed by a signal", "kill -9 $$", callUnknown, ReasonUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			env, _ := fakeAgy(t, test.body)
			if result := sendWake(t.Context(), env); result.kind != test.kind || result.reason != test.reason {
				t.Fatalf("result %+v, want kind %d reason %q", result, test.kind, test.reason)
			}
		})
	}
}

// The raw output of a call can hold the server's address and token. Neither may
// leave the package in a result.
func TestNoServerValueLeavesThePackageInAResult(t *testing.T) {
	noisy := "echo \"dial tcp " + testAddress + ": operation not permitted token=" + testToken + "\" >&2; echo \"" + testAddress + " " + testToken + "\"; exit 1"
	for _, body := range []string{noisy, strings.Replace(noisy, "operation not permitted", "connection refused", 1), strings.Replace(noisy, "operation not permitted", "other", 1)} {
		env, _ := fakeAgy(t, body)
		result := sendWake(t.Context(), env)
		if strings.Contains(result.reason, testAddress) || strings.Contains(result.reason, testToken) || strings.Contains(result.reason, "127.0.0.1") {
			t.Fatalf("a result carries a server value: %+v", result)
		}
	}
}

func TestTheConnectionCheckAsksForTheMetadataOfTheOwnChat(t *testing.T) {
	env, dir := fakeAgy(t, "exit 0")
	if result := checkConnection(t.Context(), env); result.kind != callAccepted {
		t.Fatalf("result %+v", result)
	}
	argv, err := os.ReadFile(filepath.Join(dir, "argv"))
	if err != nil || string(argv) != "agentapi\nget-conversation-metadata\nconv-1\n" {
		t.Fatalf("argv %q (%v)", argv, err)
	}
}

func TestACaptureKeepsAtMostItsLimit(t *testing.T) {
	var c capture
	big := strings.Repeat("a", 3*maxCapture)
	if n, err := c.Write([]byte(big)); err != nil || n != len(big) || c.buf.Len() != maxCapture {
		t.Fatalf("write %d %v, kept %d", n, err, c.buf.Len())
	}
	if _, err := c.Write([]byte("more")); err != nil || c.buf.Len() != maxCapture {
		t.Fatalf("kept %d after another write", c.buf.Len())
	}
}
