package plugins

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/procwatch"
	"github.com/zalkilabs/zalki/internal/statefile"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func TestRequesterProfileWireIsExactAndNegotiated(t *testing.T) {
	id := model.NewUUID()
	good := `{"op":"requester_profile","request_id":"p","args":{"message":"` + id + `"}}`
	for _, raw := range []string{good, strings.Replace(good, `"message":`, `"Message":`, 1), strings.Replace(good, `"message":"`+id+`"`, `"message":"`+id+`","message":"`+id+`"`, 1), strings.Replace(good, `"message":"`+id+`"`, `"message":null`, 1), strings.Replace(good, `"args":`, `"idempotency_key":"k","args":`, 1)} {
		checkRequesterProfileWire(t, raw, good)
	}
	status := pluginfeed.PluginFeedStatus{Access: pluginfeed.PluginAccess{Receive: true}}
	for _, enabled := range []bool{false, true} {
		status.Access.RequesterProfile = enabled
		got := grantedCapabilities(&status)
		found := false
		for _, name := range got {
			found = found || name == capRequesterProfile
		}
		if found != enabled {
			t.Fatal("PROFILE_CAPABILITY", got)
		}
	}
}

func TestRequesterProfileFailuresHaveNoResult(t *testing.T) {
	x := v2HostFixture(t)
	h := v2Host{ctx: context.Background(), feed: x.feed, binding: &x.status}
	result := v2Result{Op: "requester_profile", RequestID: "p"}
	h.requesterProfile(x.request.ID, &result)
	if result.Code == "ok" || result.Result != nil {
		t.Fatal("UNGRANTED_PROFILE", result)
	}
	raw, err := json.Marshal(result)
	if err != nil || strings.Contains(string(raw), x.asker.CWD) {
		t.Fatal("PROFILE_ERROR_ECHO", err, string(raw))
	}
}

type profileChildReply struct {
	Op        string `json:"op"`
	RequestID string `json:"request_id"`
	Code      string `json:"code"`
	Result    struct {
		Message   json.RawMessage             `json:"message"`
		Requester *bus.PluginRequesterProfile `json:"requester"`
	} `json:"result"`
}

func requesterProfileChildMain() {
	if len(os.Args) != 3 || os.Args[1] != "requester-profile-child" {
		return
	}
	if err := requesterProfileChild(os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func requesterProfileChild(resultPath string) error {
	v2TracePath = resultPath + ".trace"
	v2Trace("profile child started")
	peer := v2TestPeer{newV2PeerInput(), map[string][]model.EventMessage{}}
	if _, err := peer.next("hello"); err != nil {
		return err
	}
	if err := v2TestWrite(map[string]any{"hello": hello{Wire: wireName, Requires: []string{capInbox, capRequesterProfile}}}); err != nil {
		return err
	}
	if _, err := peer.next("hello_ok"); err != nil {
		return err
	}
	inbox, err := profileChildCall(peer, "inbox_next", "n", nil)
	if err != nil {
		return err
	}
	var message pluginfeed.PluginInboxMessage
	if inbox.Code != "ok" || json.Unmarshal(inbox.Result.Message, &message) != nil || message.ID == "" {
		return fmt.Errorf("inbox: %s", inbox.Code)
	}
	id := message.ID
	var results []profileChildReply
	for _, request := range []struct{ op, id string }{{"requester_profile", "p1"}, {"requester_profile", "p2"}, {"inbox_consume", "c"}, {"requester_profile", "p3"}} {
		v2Trace("profile child operation %s", request.id)
		reply, err := profileChildCall(peer, request.op, request.id, map[string]string{"message": id})
		if err != nil {
			return err
		}
		results = append(results, reply)
	}
	raw, err := json.Marshal(results)
	if err != nil {
		return err
	}
	if err := os.WriteFile(resultPath, raw, 0600); err != nil {
		return err
	}
	peer.drain()
	return nil
}

func profileChildCall(peer v2TestPeer, op, id string, args map[string]string) (profileChildReply, error) {
	var result profileChildReply
	request := map[string]any{"op": op, "request_id": id}
	if args != nil {
		request["args"] = args
	}
	if err := v2TestWrite(request); err != nil {
		return result, err
	}
	raw, err := peer.next("reply")
	if err != nil {
		return result, err
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return result, err
	}
	if result.Op != op || result.RequestID != id {
		return result, errors.New("wrong reply")
	}
	return result, nil
}

func TestRequesterProfileRoundTripWithRealChild(t *testing.T) {
	store, row, message, path := requesterProfileRoundTripFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, store, "profiler", io.Discard, nil) }()
	var replies []profileChildReply
	if !eventuallyWithin(v2ChildResultWait, func() bool {
		select {
		case err := <-done:
			t.Fatalf("PROFILE_HOST_ENDED_EARLY: %v; phase %s", err, v2LastChildPhase(path))
		default:
		}
		raw, err := os.ReadFile(path)
		return err == nil && json.Unmarshal(raw, &replies) == nil
	}) {
		t.Fatal("NO_PROFILE_CHILD_RESULT", v2LastChildPhase(path))
	}
	cancel()
	select {
	case <-done:
	case <-time.After(v2HostStopWait):
		t.Fatal("PROFILE_CHILD_NOT_REAPED")
	}
	checkRequesterProfileChildReplies(t, replies, row)
	checkRequesterProfileChildSettlement(t, store, message)
}

func TestRequesterProfileWireBoundsAndPrivacy(t *testing.T) {
	x := v2HostFixture(t)
	if err := x.feed.GrantPluginAccess(pluginfeed.PluginAccess{Receive: true, RequesterProfile: true}); err != nil {
		t.Fatal(err)
	}
	var err error
	x.status, err = x.feed.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	process, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	row, key, err := x.store.Register("cursor", model.NewUUID(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	x.asker = row
	service := bus.Service{Store: x.store, PluginInbox: pluginfeed.AdmitPluginInbox}
	x.request, err = service.Send(t.Context(), bus.SendRequest{Actor: row.ID, Capability: key, To: "plugin:" + x.status.ID, MessageID: model.NewUUID(), Body: v2TestBody})
	if err != nil {
		t.Fatal(err)
	}
	row.Owner = &model.ProcessRef{PID: os.Getpid(), Start: process.Start, Role: "client"}
	path := filepath.Join(x.store.Dir(), "sessions", strings.ReplaceAll(row.ID, ":", "_")+".json")
	h := v2Host{ctx: t.Context(), feed: x.feed, binding: &x.status}
	for _, large := range []bool{false, true} {
		checkRequesterProfileBound(t, x, row, path, &h, large)
	}
}

func TestRequesterProfileRawEnvelopeIsExact(t *testing.T) {
	id := model.NewUUID()
	base := `{"op":"requester_profile","request_id":"p","args":{"message":"` + id + `"}}`
	for _, raw := range []string{base, strings.Replace(base, `"op":`, `"Op":`, 1), strings.Replace(base, `"request_id":"p"`, `"request_id":"p","request_id":"q"`, 1), strings.Replace(base, `"args":`, `"idempotency_key":"","args":`, 1), strings.Replace(base, `"args":`, `"idempotency_key":null,"args":`, 1), strings.Replace(base, `"args":`, `"args":{},"args":`, 1), strings.Replace(base, `"request_id":`, `"Request_ID":`, 1), strings.Replace(base, `"op":"requester_profile"`, `"op":"read","op":"requester_profile"`, 1)} {
		f, err := readFrame(bufio.NewReader(strings.NewReader(raw + "\n")))
		if (err == nil) != (raw == base) {
			t.Fatal("RAW_PROFILE_ENVELOPE", raw, err)
		}
		if err == nil {
			if _, ok := parseCommand(f); !ok {
				t.Fatal("EXACT_PROFILE_REQUEST_REFUSED")
			}
		}
	}
	// The extra key rule is specific to the new operation, not an unrelated read.
	old := strings.Replace(base, `"requester_profile"`, `"inbox_consume"`, 1)
	old = strings.Replace(old, `"args":`, `"idempotency_key":"","args":`, 1)
	if _, err := readFrame(bufio.NewReader(strings.NewReader(old + "\n"))); err != nil {
		t.Fatal("LEGACY_OPERATION_CHANGED", err)
	}
}

func checkRequesterProfileWire(t *testing.T, raw, good string) {
	t.Helper()
	var f frame
	if err := decodeFrame([]byte(raw), &f); err != nil {
		if raw == good {
			t.Fatal("exact outer fixture refused", err)
		}
		return
	}
	cmd, ok := parseCommand(f)
	if ok != (raw == good) {
		t.Fatal("PROFILE_SHAPE", raw, ok)
	}
	if ok {
		if (&v2Host{enabled: []string{capInbox, capRead, capReply}}).allowed(cmd) {
			t.Fatal("GRANTS_IMPLIED_PROFILE")
		}
		if !(&v2Host{enabled: []string{capRequesterProfile}}).allowed(cmd) {
			t.Fatal("NEGOTIATED_PROFILE_REFUSED")
		}
	}
}

func requesterProfileRoundTripFixture(t *testing.T) (bus.Store, model.Session, model.Message, string) {
	t.Helper()
	store, _ := hostStore(t)
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "result.json")
	feed := pluginfeed.NewPluginFeed(store, "profiler")
	if err := feed.AddExternalPlugin(binary, []string{"requester-profile-child", path}); err != nil {
		t.Fatal(err)
	}
	if err := feed.ConfigurePluginScope("all"); err != nil {
		t.Fatal(err)
	}
	if err := feed.GrantPluginAccess(pluginfeed.PluginAccess{Receive: true, RequesterProfile: true}); err != nil {
		t.Fatal(err)
	}
	if err := feed.EnablePluginFeed(true); err != nil {
		t.Fatal(err)
	}
	status, err := feed.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	row, key, err := store.Register("cursor", model.NewUUID(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	process, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	row.Owner = &model.ProcessRef{PID: os.Getpid(), Start: process.Start, Role: "client"}
	row.NativeConfigDir = t.TempDir()
	nativePath := filepath.Join(store.Dir(), "sessions", strings.ReplaceAll(row.ID, ":", "_")+".json")
	encoded, err := statefile.EncodeJSON(row, bus.MaxMessageRecordBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nativePath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	service := bus.Service{Store: store, PluginInbox: pluginfeed.AdmitPluginInbox}
	message, err := service.Send(t.Context(), bus.SendRequest{Actor: row.ID, Capability: key, To: "plugin:" + status.ID, MessageID: model.NewUUID(), Body: `{"native_config_dir":"/forged"}`})
	if err != nil {
		t.Fatal(err)
	}
	return store, row, message, path
}

func checkRequesterProfileBound(t *testing.T, x *v2Fixture, row model.Session, path string, h *v2Host, large bool) {
	t.Helper()
	row.NativeConfigDir = "/private-profile-sentinel"
	if large {
		row.NativeConfigDir = "/" + strings.Repeat("<", 20000)
	}
	raw, err := statefile.EncodeJSON(row, bus.MaxMessageRecordBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	result := v2Result{Op: "requester_profile", RequestID: "p"}
	h.requesterProfile(x.request.ID, &result)
	if large {
		if result.Code != "too_large" || result.Result != nil {
			t.Fatal("UNBOUNDED_PROFILE", result.Code)
		}
		return
	}
	if result.Code != "ok" {
		t.Fatal("PROFILE_CONTROL_FAILED", result.Code)
	}
	encoded, err := encodeFrame(v2Reply{Reply: &result})
	if err != nil || len(encoded) > maxFrame {
		t.Fatal("PROFILE_FRAME", err)
	}
	checkRequesterProfileWireFields(t, encoded)
	checkRequesterProfileOrdinaryViews(t, x, row.NativeConfigDir)
}

func checkRequesterProfileWireFields(t *testing.T, encoded []byte) {
	t.Helper()
	var envelope struct {
		Reply struct {
			Result struct{ Requester map[string]json.RawMessage }
		}
	}
	if json.Unmarshal(encoded, &envelope) != nil || len(envelope.Reply.Result.Requester) != 6 {
		t.Fatal("PROFILE_FIELD_WHITELIST")
	}
	for _, key := range []string{"id", "generation", "cwd", "native_config_dir", "owner", "liveness"} {
		if _, ok := envelope.Reply.Result.Requester[key]; !ok {
			t.Fatal("PROFILE_EXPECTED_FIELD_MISSING", key)
		}
	}
	var owner map[string]json.RawMessage
	if json.Unmarshal(envelope.Reply.Result.Requester["owner"], &owner) != nil || len(owner) != 3 || owner["pid"] == nil || owner["start"] == nil || owner["role"] == nil {
		t.Fatal("PROFILE_OWNER_FIELD_WHITELIST")
	}
}

func checkRequesterProfileOrdinaryViews(t *testing.T, x *v2Fixture, profile string) {
	t.Helper()
	list, err := x.store.List()
	if err != nil {
		t.Fatal(err)
	}
	discovered, err := x.store.Discover()
	if err != nil {
		t.Fatal(err)
	}
	next, code := x.feed.NextPluginInbox(&x.status)
	if code != "ok" || next == nil {
		t.Fatal("ORDINARY_INBOX_CONTROL", code)
	}
	read, err := x.feed.ReadPluginInboxMessage(x.request.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range []any{list, discovered, next, json.RawMessage(read)} {
		raw, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(profile)) || bytes.Contains(raw, []byte("native_config_dir")) {
			t.Fatal("PROFILE_LEAKED_OUTSIDE_OP", string(raw))
		}
	}
}

func checkRequesterProfileChildReplies(t *testing.T, replies []profileChildReply, row model.Session) {
	t.Helper()
	if len(replies) != 4 {
		t.Fatal("PROFILE_REPLY_COUNT", len(replies))
	}
	for _, reply := range replies[:2] {
		got := reply.Result.Requester
		if reply.Code != "ok" || got == nil || got.ID != row.ID || got.Generation != row.Generation || got.NativeConfigDir != row.NativeConfigDir || got.Owner == nil || *got.Owner != *row.Owner {
			t.Fatal("PROFILE_CHILD_LOST_PROVENANCE", reply)
		}
	}
	if replies[2].Code != "ok" || replies[3].Code != "denied" || replies[3].Result.Requester != nil {
		t.Fatal("CONSUMED_PROFILE_CHILD", replies)
	}
}

func checkRequesterProfileChildSettlement(t *testing.T, store bus.Store, message model.Message) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(store.Dir(), "messages", message.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var final model.Message
	if json.Unmarshal(raw, &final) != nil || final.AcknowledgedAt == "" {
		t.Fatal("PROFILE_CONSUME_NOT_DURABLE")
	}
	rows, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, discovered := range rows {
		if discovered.NativeConfigDir != "" {
			t.Fatal("DISCOVERY_PROFILE_LEAK")
		}
	}
}
