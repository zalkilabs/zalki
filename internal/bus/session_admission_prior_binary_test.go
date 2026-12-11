package bus

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestAdmissionPinnedRC13CanReadOriginalRecordsButDoesNotEnforceHold(t *testing.T) {
	binary := os.Getenv("ZALKI_ADMISSION_RC13")
	expected := os.Getenv("ZALKI_ADMISSION_RC13_SHA256")
	if binary == "" || expected == "" {
		t.Skip("isolated pinned rc.13 binary was not supplied")
	}
	raw, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != expected {
		t.Fatal("prior binary differs from its pinned build")
	}
	b := newAdmissionBed(t)
	caller, key := b.addChat(t, &b.owner)
	sidecar := filepath.Join(b.store.dir, "admission", "grok-v1", admissionSubjectOf(b.chat).filename())
	before, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	command := func(args []string, input []byte, capability string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, append([]string{"--state", b.store.dir, "--log-level", "off"}, args...)...)
		cmd.Env = append(os.Environ(), "ZALKI_CAPABILITY="+capability)
		cmd.Stdin = bytes.NewReader(input)
		out, err := cmd.CombinedOutput()
		t.Logf("pinned rc.13 command=%v exit=%d sha256=%s", args, cmd.ProcessState.ExitCode(), expected)
		if err != nil {
			t.Fatalf("prior binary: %s: %v", out, err)
		}
		return out
	}
	listed := command([]string{"list"}, nil, "")
	if !bytes.Contains(listed, []byte(b.chat.ID)) {
		t.Fatal("rc.13 could not read its original session with sidecar present")
	}
	id := newID()
	request, _ := json.Marshal(map[string]string{"actor": caller.ID, "to": b.chat.ID, "message_id": id, "body": "old loaded code still follows rc.13 admission"})
	command([]string{"send"}, request, key)
	old, err := b.store.message(id)
	if err != nil || old.To != b.chat.ID {
		t.Fatal("old-version limit was not reproduced", err)
	}
	after, err := os.ReadFile(sidecar)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("old writer altered or released a new hold", err)
	}
	if _, err := b.send(t, newID(), "new reader still enforces hold"); !isAdmissionPreAcceptance(err) {
		t.Fatal("old writer weakened new admission", err)
	}
}
