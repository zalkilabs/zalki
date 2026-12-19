package main

import (
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func TestPluginRequesterProfileGrantNeedsOwnerTerminal(t *testing.T) {
	binary, store, _, _ := capabilityOwnerFixture(t)
	if _, err := pluginOwnerCLI(t, binary, store.Dir(), "grant", "external", "--requester-profile"); err == nil {
		t.Fatal("PROFILE_WITHOUT_RECEIVE")
	}
	capabilityCLIOK(t, binary, store.Dir(), "grant", "external", "--status", "--receive", "--requester-profile")
	status := readCapabilityOwnerStatus(t, binary, store.Dir())
	before, _ := json.Marshal(status.Access)
	command := exec.CommandContext(t.Context(), binary, "--state", store.Dir(), "plugins", "grant", "external", "--receive", "--requester-profile")
	if raw, err := command.CombinedOutput(); err == nil || !strings.Contains(string(raw), "own terminal") {
		t.Fatal("PIPE_GRANTED_PROFILE", string(raw), err)
	}
	t.Setenv("ZALKI_ACTOR", "codex:00000000-0000-4000-8000-000000000001")
	if raw, err := pluginOwnerCLI(t, binary, store.Dir(), "grant", "external", "--receive", "--requester-profile"); err == nil || !strings.Contains(string(raw), "identified by its client") {
		t.Fatal("IDENTIFIED_CHAT_GRANTED_PROFILE", string(raw), err)
	}
	t.Setenv("ZALKI_ACTOR", "")
	after, _ := json.Marshal(readCapabilityOwnerStatus(t, binary, store.Dir()).Access)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("REFUSAL_CHANGED_PROFILE_GRANT")
	}
	raw, err := pluginOwnerCLI(t, binary, store.Dir(), "status", "external")
	if err != nil || !strings.Contains(string(raw), "Requester profile: granted") {
		t.Fatal("PLAIN_STATUS_HIDES_PROFILE_GRANT", string(raw), err)
	}
	if !status.Access.RequesterProfile || !status.Access.Receive {
		t.Fatal("OWNER_PROFILE_GRANT_MISSING")
	}
	capabilityCLIOK(t, binary, store.Dir(), "grant", "external", "--status", "--receive")
	if readCapabilityOwnerStatus(t, binary, store.Dir()).Access.RequesterProfile {
		t.Fatal("OMITTED_PROFILE_SURVIVED")
	}
	raw, err = pluginOwnerCLI(t, binary, store.Dir(), "status", "external")
	if err != nil || strings.Contains(string(raw), "Requester profile:") {
		t.Fatal("LEGACY_STATUS_INVENTED_PROFILE_GRANT", string(raw), err)
	}
}

func TestPluginUpdateDropsRequesterProfileGrant(t *testing.T) {
	p := &pluginInstaller{update: &pluginfeed.PluginFeedStatus{Access: pluginfeed.PluginAccess{Status: true, Receive: true, RequesterProfile: true}, Install: &pluginfeed.PluginInstallReceipt{Access: []byte(`{"status":true,"receive":true,"send":false,"read":false}`)}}}
	p.source.Manifest.Access.Status = true
	p.source.Manifest.Access.Receive = true
	if p.retainedUpdateAccess().RequesterProfile {
		t.Fatal("UPDATE_PROFILE_RETAINED")
	}
}
