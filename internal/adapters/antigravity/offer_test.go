package antigravity

import (
	"os"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/clientconfig"
)

func (h *stubHost) OfferListener() agent.ListenerOffer { return h.offer }

func offeredHost() *stubHost {
	return &stubHost{offer: agent.ListenerOffer{Offered: true, ConfigFile: "/cfg dir/config.json", StateDir: "/state's/dir"}}
}

// The model is told the one exact command: the zalki binary of the hook, the
// pinned arguments of the install, then "agy-listen --start".
func TestAnOfferedChatIsToldTheExactCommand(t *testing.T) {
	host := offeredHost()
	_, out, err := hookWith(host, "Activity")
	if err != nil {
		t.Fatal(err)
	}
	want := clientconfig.ListenCommand(hookBinary(), []string{"--config", "/cfg dir/config.json", "--state", "/state's/dir"}, "agy-listen", "--start")
	if !strings.Contains(out, strings.ReplaceAll(strings.ReplaceAll(want, `\`, `\\`), `"`, `\"`)) {
		t.Fatalf("the hook output does not name the exact command %s:\n%s", want, out)
	}
	if !strings.HasPrefix(want, "'") || !strings.HasSuffix(want, "'agy-listen' '--start'") {
		t.Fatalf("the command is not quoted as the hook command is: %s", want)
	}
}

func TestTheCommandIsTheSameOnEveryOffer(t *testing.T) {
	first := helperCommand("/c.json", "/s")
	for range 5 {
		if again := helperCommand("/c.json", "/s"); again != first {
			t.Fatalf("the command changed: %q then %q", first, again)
		}
	}
	if offerText(first) != offerText(helperCommand("/c.json", "/s")) {
		t.Fatal("the offer text changed between two offers")
	}
}

// The text keeps the permission decision with the user, and it advises no
// permanent allow rule: how agy matches such a rule is not known.
func TestTheOfferTextLeavesThePermissionToTheUser(t *testing.T) {
	text := offerText(helperCommand("/c.json", "/s"))
	for _, must := range []string{"the user decides", "do not retry after a refusal", "do not change permissions", "never change the command", "outside the terminal sandbox", "ZALKI_AGY_WAKE_READY", "ZALKI_AGY_WAKE_FAILED", "tell the user the reason once and do not run it again"} {
		if !strings.Contains(text, must) {
			t.Errorf("the offer text lacks %q: %s", must, text)
		}
	}
	for _, mustNot := range []string{"always allow", "Always allow", "persist", "Persist", "permanent", "starts with", "start with"} {
		if strings.Contains(text, mustNot) {
			t.Errorf("the offer text advises or names a permanent rule (%q): %s", mustNot, text)
		}
	}
}

// Nothing is added when core makes no offer, and a host that cannot offer is not
// asked.
func TestNoOfferNoText(t *testing.T) {
	host := &stubHost{pending: "a message"}
	_, out, err := hookWith(host, "Activity")
	if err != nil || strings.Contains(out, "agy-listen") || !strings.Contains(out, "a message") {
		t.Fatalf("output %q, error %v", out, err)
	}
	if got := offerPart(struct{ agent.HookHost }{}); got != "" {
		t.Fatalf("a host that cannot offer produced %q", got)
	}
}

// The offer comes with the messages, in one system message.
func TestTheOfferGoesWithThePendingMessagesInOneReply(t *testing.T) {
	host := offeredHost()
	host.pending = "a pending message"
	_, out, err := hookWith(host, "Activity")
	if err != nil || strings.Count(out, "\n") != 1 || !strings.Contains(out, "a pending message") || !strings.Contains(out, "agy-listen") {
		t.Fatalf("output %q, error %v", out, err)
	}
}

// A Stop never offers: the helper is offered at a model call only.
func TestAStopMakesNoOffer(t *testing.T) {
	host := offeredHost()
	host.pending = "text"
	_, out, _ := hookWith(host, "Stop")
	if strings.Contains(out, "agy-listen") {
		t.Fatalf("a Stop carried the offer: %s", out)
	}
}

func TestTheDoctorSaysWhenAgyBelongsToAnotherUser(t *testing.T) {
	dir := t.TempDir()
	agy := dir + "/agy"
	if err := os.WriteFile(agy, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	previousLook, previousOwned := lookAgy, ownedByUser
	t.Cleanup(func() { lookAgy, ownedByUser = previousLook, previousOwned })
	lookAgy = func() (string, error) { return agy, nil }
	in := agent.DiagnosticInput{Home: t.TempDir(), Found: true}
	count := func(a Adapter) int {
		n := 0
		for _, c := range a.Checks(in) {
			if strings.Contains(c.Name, "not owned by you") {
				n++
				if c.Status != "note" || !strings.Contains(c.Fix, "antigravity.idle_wake false") {
					t.Fatalf("check %+v", c)
				}
			}
		}
		return n
	}
	ownedByUser = func(os.FileInfo) bool { return false }
	if count(New(true)) != 1 {
		t.Fatal("an agy of another user was not reported")
	}
	if count(New(false)) != 0 {
		t.Fatal("it was reported although idle wake is off")
	}
	ownedByUser = func(os.FileInfo) bool { return true }
	if count(New(true)) != 0 {
		t.Fatal("an agy of the user was reported")
	}
	lookAgy = func() (string, error) { return "", os.ErrNotExist }
	ownedByUser = func(os.FileInfo) bool { return false }
	if count(New(true)) != 0 {
		t.Fatal("a missing agy was reported as owned by another")
	}
}

func TestTheNotesNameTheHelperTheLimitAndTheOffSwitch(t *testing.T) {
	d := New(true).Descriptor()
	all := strings.Join(d.Notes, "\n") + "\n" + d.InstallNotice
	for _, want := range []string{idleWakeNote, reopenedChatNote, "zalki config set antigravity.idle_wake false", "agentapi", "can change"} {
		if !strings.Contains(all, want) {
			t.Errorf("the texts lack %q", want)
		}
	}
	if !strings.Contains(d.InstallNotice, idleWakeFact) {
		t.Error("the install notice does not carry the one factual line")
	}
	off := New(false).Descriptor()
	if text := strings.Join(off.Notes, "\n") + off.InstallNotice; strings.Contains(text, "agentapi") || !strings.Contains(text, "idle wake is off") {
		t.Fatalf("the texts with idle wake off: %s", text)
	}
}

// The doctor says how to start the helper by hand, with the same command that the
// hook offers, when a chat has refused it or it failed.
func TestTheDoctorGivesTheCommandToStartTheHelperByHand(t *testing.T) {
	in := agent.DiagnosticInput{Home: t.TempDir(), Found: true, HasSessions: true, Binary: "/opt/zalki bin/zalki", ConfigFile: "/c/config.json", StateDir: "/s/state"}
	want := clientconfig.ListenCommand("/opt/zalki bin/zalki", []string{"--config", "/c/config.json", "--state", "/s/state"}, "agy-listen", "--start")
	find := func(a Adapter, in agent.DiagnosticInput) *agent.Check {
		for _, c := range a.Checks(in) {
			if strings.Contains(c.Name, "wake helper") {
				return &c
			}
		}
		return nil
	}
	got := find(New(true), in)
	if got == nil || got.Status != "note" || !strings.Contains(got.Fix, want) || strings.Contains(got.Fix, "always allow") {
		t.Fatalf("check %+v, want a note with %s", got, want)
	}
	if find(New(false), in) != nil {
		t.Fatal("the doctor explained the helper although idle wake is off")
	}
	none := in
	none.HasSessions = false
	if find(New(true), none) != nil {
		t.Fatal("the doctor explained the helper although no Antigravity chat exists")
	}
	missing := in
	missing.Binary = ""
	if find(New(true), missing) != nil {
		t.Fatal("the doctor gave a command with no binary")
	}
}
