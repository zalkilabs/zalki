package mcpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
)

func (f attestedFixture) recordCall(t *testing.T, callID string) error {
	t.Helper()
	if _, err := os.Lstat(f.callRecordPath(callID)); err == nil {
		return errors.New("the fixture call record already exists before PreToolUse")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	path := filepath.Join(f.service.Store.Dir(), "sessions", strings.ReplaceAll(f.sender.ID, ":", "_")+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(agent.HookInput{
		SessionID: strings.TrimPrefix(f.sender.ID, "codex:"), Event: "PreToolUse",
		ToolUseID: callID, ToolName: "mcp__zalki__send_message",
	})
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := f.service.Hook(t.Context(), "codex", bytes.NewReader(payload), &out); err != nil {
		return err
	}
	after, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if out.Len() != 0 || !bytes.Equal(before, after) {
		t.Fatal("a PreToolUse hook produced output or changed the stored session")
	}
	return f.checkCallRecord(callID, before)
}

func (f attestedFixture) checkCallRecord(callID string, sessionRaw []byte) error {
	var current struct {
		Generation string `json:"generation"`
	}
	if err := json.Unmarshal(sessionRaw, &current); err != nil {
		return err
	}
	raw, err := os.ReadFile(f.callRecordPath(callID))
	if err != nil {
		return err
	}
	var record struct {
		Actor      string `json:"actor"`
		Generation string `json:"generation"`
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return err
	}
	if record.Actor != f.sender.ID || record.Generation != current.Generation {
		return errors.New("the hook did not record the fixture's current registration")
	}
	return nil
}

func (f attestedFixture) callRecordPath(callID string) string {
	sum := sha256.Sum256([]byte(callID))
	return filepath.Join(f.service.Store.Dir(), "calls", hex.EncodeToString(sum[:16])+".json")
}
