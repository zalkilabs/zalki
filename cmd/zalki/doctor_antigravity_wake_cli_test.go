package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestBinaryDoctorAntigravityIdleWake(t *testing.T) {
	w := newAgyWorldIn(t, codexDiagnosticTestDir(t))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	a := startFakeAgy(ctx, t, copyAsAgy(t))
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\nprintf '1.5.18\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + w.home, "PATH=" + bin, "LC_ALL=C"}
	run := func(t *testing.T, args ...string) string {
		t.Helper()
		result := a.run(t, env, "", w.zalki(append([]string{"--log-level", "off"}, args...)...)...)
		if result.Code != 0 {
			t.Fatalf("%v: exit %d\n%s", args, result.Code, result.Out)
		}
		return result.Out
	}

	if err := os.MkdirAll(filepath.Join(w.home, ".gemini", "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	run(t, "upgrade", "--config-only")
	w.hook(t, a, "SessionStart", agyTestChat)
	helperCommand := offeredCommand(t, w.hookOutput(t, a))
	w.hook(t, a, "Stop", agyTestChat)

	enabledNotes := []string{
		"Antigravity CLI: with the Zalki helper running, an idle chat that is open on screen is woken when a message arrives; otherwise the message waits for the chat's next model call.",
		"A chat that is opened again in a new agy process has no wake helper until the chat starts one: the chat is asked to start it again once for each start of agy. If agy's permission rules or its auto mode allow the command, the helper starts without a question to you.",
		"Idle Antigravity chats are woken through Antigravity's internal agentapi command, run by a Zalki helper that the chat starts; this interface is not documented for the CLI and can change. Turn it off with: zalki config set antigravity.idle_wake false.",
		"Antigravity: agents[].receive is the value without a listener. A session with an armed listener can wake an idle chat by itself; sessions[].receive shows each session.",
	}
	disabledNotes := []string{
		"Antigravity idle wake is off. A message reaches a running chat before its next model call or when its turn ends, and an idle chat gets it at its next hook.",
	}
	t.Run("enabled without helper", func(t *testing.T) {
		checkAgyDoctorWake(t, run, "wakes the chat only while its listener runs", model.WakeNoListener, false, enabledNotes)
	})
	address := filepath.Join(t.TempDir(), "ls")
	if started := w.runStart(t, a, w.shellEnv(a, address, agyToken), helperCommand...); started.Code != 0 || started.Out != agyReadyLine+"\n" {
		t.Fatalf("start: %+v", started)
	}
	pid := checkHelperLives(t, w)
	t.Run("enabled with helper", func(t *testing.T) {
		checkAgyDoctorWake(t, run, "wakes the chat only while its listener runs", model.WakeNoListener, true, enabledNotes)
	})
	run(t, "config", "set", "antigravity.idle_wake", "false")
	t.Run("disabled", func(t *testing.T) {
		checkAgyDoctorWake(t, run, "waits for the chat's next step", model.WakeNextHook, false, disabledNotes)
	})
	a.stop(t)
	if !processGoneWithin(pid, 12*time.Second) {
		t.Fatal("the helper did not end with its client process")
	}
}

func checkAgyDoctorWake(t *testing.T, run func(*testing.T, ...string) string, idleWords string, clientWake model.WakeState, wantIdleWake bool, wantNotes []string) {
	t.Helper()
	const oldClaim = "Antigravity cannot wake an idle chat"
	const helperCheck = "Antigravity: a chat is asked once for each start or resume to run the wake helper"
	enabled := clientWake == model.WakeNoListener
	plain := run(t, "doctor")
	const supportPrefix = "Antigravity: reply: "
	wantLine := supportPrefix + "yes; while busy: at the chat's next step; when idle: " + idleWords
	if strings.Count(plain, supportPrefix) != 1 || !strings.Contains(plain, wantLine+"\n") || strings.Contains(plain, oldClaim) ||
		strings.Contains(plain, helperCheck+"\n") != enabled {
		t.Errorf("doctor text did not give the expected Antigravity wake guidance:\n%s", plain)
	}

	var report struct {
		Agents   []bus.AgentDiagnostic     `json:"agents"`
		Sessions []model.SessionDiagnostic `json:"sessions"`
		Notes    []string                  `json:"notes"`
		Checks   []doctorCheck             `json:"checks"`
	}
	if err := json.Unmarshal([]byte(run(t, "doctor", "--json")), &report); err != nil {
		t.Fatal(err)
	}
	client := slices.IndexFunc(report.Agents, func(row bus.AgentDiagnostic) bool { return row.Kind == "antigravity" })
	if client < 0 || !report.Agents[client].Found || report.Agents[client].Wake != clientWake {
		t.Fatalf("doctor agents = %+v, want Antigravity with wake %q", report.Agents, clientWake)
	}
	session := slices.IndexFunc(report.Sessions, func(row model.SessionDiagnostic) bool { return row.ID == "antigravity:"+agyTestChat })
	if session < 0 || report.Sessions[session].Receive.IdleWake != wantIdleWake {
		t.Fatalf("doctor sessions = %+v, want idle_wake=%t for the fixture chat", report.Sessions, wantIdleWake)
	}
	if got := slices.ContainsFunc(report.Checks, func(row doctorCheck) bool { return row.Name == helperCheck }); got != enabled {
		t.Errorf("doctor JSON lists the Antigravity helper check: %t, want %t", got, enabled)
	}
	checkAgyDoctorNotes(t, report.Notes, wantNotes)
}

func checkAgyDoctorNotes(t *testing.T, reportNotes, wantNotes []string) {
	t.Helper()
	var notes []string
	for _, note := range reportNotes {
		if strings.HasPrefix(note, "Antigravity") || strings.HasPrefix(note, "Idle Antigravity") ||
			strings.HasPrefix(note, "If an Antigravity chat") || strings.HasPrefix(note, "A chat that is opened again in a new agy process") {
			notes = append(notes, note)
		}
	}
	if !slices.Equal(notes, wantNotes) {
		t.Errorf("doctor Antigravity notes = %q, want %q", notes, wantNotes)
	}
}
