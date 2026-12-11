package grok

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/procwatch"
)

func TestSessionOwnerKeepsBothSameProcessChats(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	info, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	other := "00000000-0000-4000-8000-000000000021"
	writeRows(t, dir, []map[string]any{
		{"session_id": chatID, "pid": info.PID, "pid_start": info.Start, "opened_at": "2026-12-01T00:00:00Z"},
		{"session_id": other, "pid": info.PID, "pid_start": info.Start, "opened_at": "2026-12-11T00:00:00Z"},
	})
	for _, id := range []string{chatID, other} {
		owner, err := (Adapter{}).SessionOwner("", id)
		if err != nil || owner == nil || owner.PID != info.PID || owner.Start != info.Start {
			t.Fatal("same-process row lost", id, owner, err)
		}
	}
}

func TestSessionOwnerRejectsIncompleteOrAmbiguousNativeList(t *testing.T) {
	dir := t.TempDir()
	info, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	valid := map[string]any{"session_id": chatID, "pid": info.PID, "pid_start": info.Start}
	for name, rows := range map[string]any{
		"duplicate id":    []any{valid, valid},
		"case duplicate":  []any{valid, map[string]any{"session_id": strings.ToUpper(chatID), "pid": info.PID}},
		"incomplete peer": []any{valid, map[string]any{"session_id": "peer"}},
		"null":            nil,
		"object":          valid,
	} {
		t.Run(name, func(t *testing.T) {
			writeRows(t, dir, rows)
			owner, err := (Adapter{}).SessionOwner(dir, chatID)
			if err == nil || owner != nil {
				t.Fatal("accepted unproven list", owner, err)
			}
		})
	}
	writeRows(t, dir, []any{map[string]any{"session_id": chatID, "pid": info.PID, "pid_start": "not-the-process-start"}})
	if owner, err := (Adapter{}).SessionOwner(dir, chatID); err != nil || owner != nil {
		t.Fatal("stale process start accepted", owner, err)
	}
	path := filepath.Join(dir, activeSessionsFile)
	target := filepath.Join(dir, "saved.json")
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if owner, err := (Adapter{}).SessionOwner(dir, chatID); err == nil || owner != nil {
		t.Fatal("symlink accepted", owner, err)
	}
}

func TestSessionOwnerNativeDarwinMicrosecondStart(t *testing.T) {
	for _, raw := range []string{`1733920439123456`, `"1733920439123456"`, `"1733920439.123456"`} {
		if !nativeStartMatches(json.RawMessage(raw), "1733920439.123456") {
			t.Fatal("captured native start rejected", raw)
		}
	}
	for _, raw := range []string{`1733920439123457`, `0`, `-1`, `true`, `"bad"`} {
		if nativeStartMatches(json.RawMessage(raw), "1733920439.123456") {
			t.Fatal("mismatched native start accepted", raw)
		}
	}
}
