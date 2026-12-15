package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func TestPluginSupervisorFirstStartSaveFencesOffer(t *testing.T) {
	for _, test := range []struct {
		name      string
		published bool
	}{
		{name: "before publication"},
		{name: "after publication", published: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkFirstStartSaveFencesOffer(t, test.published)
		})
	}
}

func checkFirstStartSaveFencesOffer(t *testing.T, published bool) {
	t.Helper()
	s, fake, clock := notifySupervisor(t)
	p := startWithUnconfirmedSave(t, s, published)
	host, pid := p.host, p.host.cmd.Process.Pid
	if len(fake.calls(t)) != 0 {
		t.Fatal("the banner ran before the start was confirmed")
	}

	s.saveRun = saveRunState
	s.handle(hostEvent{name: "demo", host: host, frame: &hostFrame{
		Phase: "ready", Installation: p.binding.id, Epoch: p.binding.epoch,
		Revision: p.binding.revision, HostPID: pid, PluginPID: pid,
	}})
	run := savedRun(t, s)
	if p.host != host || p.unsaved || run.State != runRunning || run.NotificationState != notifyQueued {
		t.Fatalf("the matching ready event did not save the live host and its queued intent: %+v", run)
	}

	names := []string{"demo"}
	s.offerQueued(names)
	s.offerQueued(names)
	if count := len(s.notify.queue); count != 1 {
		t.Fatalf("offered %d intents after confirming the start, want 1", count)
	}
	drain(t, s, clock)
	s.offerQueued(names)
	run = savedRun(t, s)
	if run.NotificationState != notifyDispatched || len(fake.calls(t)) != 1 || len(s.notify.queue) != 0 {
		t.Fatalf("expected one durable dispatch and no second offer, state %q", run.NotificationState)
	}
}

func startWithUnconfirmedSave(t *testing.T, s *supervisor, published bool) *supervised {
	t.Helper()
	id := installationID(t, s.state, "demo")
	prior := pluginRunState{Schema: 1, Installation: id, State: runStopped, RestartSeq: 7}
	writeRun(t, s, prior)
	path := runStatePath(s.state, "demo")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	saves := 0
	s.saveRun = func(dir, name string, run pluginRunState) error {
		saves++
		if !published {
			return errors.New("run write failed before publication")
		}
		return errors.Join(saveRunState(dir, name, run), errors.New("run directory sync failed"))
	}
	p := startDemo(t, s)
	host := p.host
	s.refresh("demo", p, p.binding)
	s.offerQueued([]string{"demo"})
	if p.host != host || !p.unsaved || saves != 1 || len(s.notify.queue) != 0 {
		t.Fatalf("unconfirmed start changed host %v, unsaved %v, writes %d, offers %d",
			p.host != host, p.unsaved, saves, len(s.notify.queue))
	}
	checkFirstStartPublication(t, path, before, p.run, published)
	return p
}

func checkFirstStartPublication(t *testing.T, path string, before []byte, run pluginRunState, published bool) {
	t.Helper()
	if run.State != runStarting || !run.Notified || run.NotificationState != notifyQueued || run.RestartSeq != 7 {
		t.Fatalf("starting record lost its intent or existing restart sequence: %+v", run)
	}
	expected := before
	if published {
		var err error
		expected, err = json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(actual, expected) {
		t.Fatalf("run record differs from the expected publication at cut %v: %v", published, err)
	}
}
