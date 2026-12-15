package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestOfficialSDKDiscoveryAndToolValidation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	service := newTestService(t)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := newServer(service).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "zalki-test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	instructions := session.InitializeResult().Instructions
	for _, guidance := range []string{
		"Continue useful work; yield when waiting for deferred or next-turn delivery.",
		"body_deferred: wait for native delivery; never ack a message you have not seen.",
		"If a delivered message was shortened, ack_message it and read it by message_id.",
		"Acceptance is not acknowledgement.",
		"no ACK-only messages",
	} {
		if !strings.Contains(instructions, guidance) {
			t.Fatalf("missing model guidance %q", guidance)
		}
	}
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 7 {
		t.Fatalf("found %d tools", len(tools.Tools))
	}
	for _, tool := range tools.Tools {
		assertToolOutputSchema(t, tool)
	}
	assertToolCallValidation(t, ctx, session)
}

func assertToolOutputSchema(t *testing.T, tool *mcp.Tool) {
	t.Helper()
	encoded, err := json.Marshal(tool.OutputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if tool.Name == "list_agents" {
		assertAgentOutputSchema(t, tool.Description, encoded)
	}
	var schema struct {
		Properties map[string]struct {
			Type       json.RawMessage            `json:"type"`
			Items      map[string]json.RawMessage `json:"items"`
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(encoded, &schema); err != nil {
		t.Fatalf("%s has an incompatible output schema: %s: %v", tool.Name, encoded, err)
	}
	data := schema.Properties["data"]
	if tool.Name == "list_agents" {
		if !bytes.Contains(data.Type, []byte(`"array"`)) || string(data.Items["type"]) != `"object"` {
			t.Fatalf("discovery must describe an array of records: %s", encoded)
		}
		return
	}
	if string(data.Type) != `"object"` {
		t.Fatalf("%s must describe an object: %s", tool.Name, encoded)
	}
	assertToolRecordProperties(t, tool.Name, data.Properties, encoded)
}

func assertToolRecordProperties(t *testing.T, tool string, fields map[string]json.RawMessage, encoded []byte) {
	t.Helper()
	const stringType = `{"type":"string"}`
	switch tool {
	case "list_messages":
		assertInboxOutputFields(t, encoded)
		if !bytes.Contains(fields["messages"], []byte(`"array"`)) || !bytes.Contains(fields["more"], []byte(`"boolean"`)) {
			t.Fatalf("inbox must expose a typed bounded page: %s", encoded)
		}
	case "watch_agent":
		if string(fields["status"]) != stringType || string(fields["to"]) != stringType {
			t.Fatalf("watch must describe a one-shot result: %s", encoded)
		}
	case "set_task":
		if string(fields["task"]) != stringType {
			t.Fatalf("set_task must describe the stored claim: %s", encoded)
		}
	default:
		_, hasStatus := fields["status"]
		if string(fields["id"]) != stringType || string(fields["state"]) != stringType || hasStatus {
			t.Fatalf("%s must describe a message receipt with state: %s", tool, encoded)
		}
	}
}

func assertInboxOutputFields(t *testing.T, encoded []byte) {
	t.Helper()
	for _, internal := range []string{"schema", "target_generation", "requested_to", "receipt", "status"} {
		if bytes.Contains(encoded, []byte(`"`+internal+`"`)) {
			t.Fatalf("inbox schema repeats journal/transport field %s", internal)
		}
	}
}

func assertToolCallValidation(t *testing.T, ctx context.Context, session *mcp.ClientSession) {
	t.Helper()
	assertHealthyToolResponse(t, ctx, session)
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"body": "missing required identity"}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("SDK accepted missing required tool arguments")
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{"unexpected": true}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("SDK accepted unknown properties")
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{
		"actor": "fixture", "capability": "fixture", "to": "fixture", "message_id": "fixture", "body": "reply", "reply_to": "fixture",
	}})
	if err != nil || !result.IsError {
		t.Fatal("obsolete manual reply routing should be rejected; use reply_message", err)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{
		"actor": "fixture", "capability": "fixture", "to": "fixture", "message_id": "not-a-uuid", "body": "ping",
	}})
	if err != nil || !result.IsError {
		t.Fatal("invalid identity was accepted", err)
	}
	encoded, _ := json.Marshal(result.StructuredContent)
	var failure struct {
		Error ToolError `json:"error"`
	}
	if err := json.Unmarshal(encoded, &failure); err != nil || failure.Error.Code != model.CodeInvalidIdentity {
		t.Fatalf("domain failure has no structured stable code: %s %v", encoded, err)
	}
}

func assertHealthyToolResponse(t *testing.T, ctx context.Context, session *mcp.ClientSession) {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{}})
	if err != nil || result.IsError {
		t.Fatalf("%+v %v", result, err)
	}
	encodedRuntime, _ := json.Marshal(result.StructuredContent)
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(encodedRuntime, &envelope); err != nil || envelope["runtime"] != nil {
		t.Fatalf("healthy result repeated runtime diagnostics: %s %v", encodedRuntime, err)
	}
	if session.InitializeResult().ServerInfo.Version != bus.BuildVersion() {
		t.Fatal("loaded build missing from MCP initialization")
	}
}

// warmFreshBinary runs a binary the test has just written once, under its own
// bound. A slow first start of a new executable then fails here as "binary did
// not start", and not later as a timeout of the MCP initialize.
func warmFreshBinary(t *testing.T, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	started := time.Now()
	if out, err := exec.CommandContext(ctx, path, "version").CombinedOutput(); err != nil {
		t.Fatalf("binary did not start within %s: %v %s", time.Since(started).Round(time.Millisecond), err, out)
	}
	t.Logf("first start of the fresh binary took %s", time.Since(started).Round(time.Millisecond))
}

// mcpStageTimeout is the time the MCP stage of the upgrade test has after the
// binary has started.
const mcpStageTimeout = 20 * time.Second

// mcpStageContext warms a freshly written binary, and only then starts the clock
// of the MCP stage. The warm-up has its own 60 s bound. A context created before
// it would let a slow first start use up the time of the MCP stage.
func mcpStageContext(t *testing.T, path string) (context.Context, context.CancelFunc) {
	t.Helper()
	warmFreshBinary(t, path)
	return context.WithTimeout(context.Background(), mcpStageTimeout)
}

// A start that takes 1 s must not shorten the MCP stage: its context is created
// after the warm-up, so nearly all of the stage time is left.
func TestMCPStageClockStartsAfterWarmUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake binary is a shell script")
	}
	slow := filepath.Join(t.TempDir(), "slow-start")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nsleep 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := mcpStageContext(t, slow)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("the MCP stage context has no deadline")
	}
	if left := time.Until(deadline); left < mcpStageTimeout-500*time.Millisecond {
		t.Fatalf("the warm-up used the MCP stage time: %s left of %s", left.Round(time.Millisecond), mcpStageTimeout)
	}
}

// doctorJSON runs the doctor of the real binary and returns its JSON report. The
// doctor exits 1 when it finds a problem and still prints the whole report.
func doctorJSON(ctx context.Context, t *testing.T, binary, state string) []byte {
	t.Helper()
	out, err := exec.CommandContext(ctx, binary, "--state", state, "doctor", "--json").Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		t.Fatal(err)
	}
	return out
}

func TestBinaryLoadedBuildSurvivesOnDiskUpgrade(t *testing.T) {
	binary := os.Getenv("ZALKI_TEST_BINARY")
	if binary == "" {
		t.Skip("set ZALKI_TEST_BINARY for stdio upgrade integration")
	}
	dir := t.TempDir()
	copyPath := filepath.Join(dir, "zalki")
	bytesOnDisk, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(copyPath, bytesOnDisk, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := mcpStageContext(t, copyPath)
	defer cancel()
	state := filepath.Join(dir, "state")
	store := bus.StoreAt(state, bus.WithRegistry(adapters.Builtin()))
	actor, key, err := store.Register("cursor", "00000000-0000-4000-8000-000000000011", "/fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "upgrade-fixture", Version: "0"}, nil)
	serverCommand := exec.CommandContext(ctx, copyPath, "--state", state, "mcp")
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: serverCommand}, nil)
	if err != nil {
		t.Fatalf("MCP initialize did not finish (the binary had started): %v", err)
	}
	defer session.Close()
	call := func() *bus.RuntimeStatus {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_messages", Arguments: map[string]any{"actor": actor.ID, "capability": key}})
		if err != nil || result.IsError {
			t.Fatalf("runtime call failed: %+v %v", result, err)
		}
		b, _ := json.Marshal(result.StructuredContent)
		var value struct {
			Runtime *bus.RuntimeStatus `json:"runtime"`
		}
		if err := json.Unmarshal(b, &value); err != nil {
			t.Fatal(err)
		}
		return value.Runtime
	}
	if warning := call(); warning != nil {
		t.Fatal("healthy tool result included runtime diagnostics")
	}
	loadedHash := sha256.Sum256(bytesOnDisk)
	before := bus.RuntimeStatus{PID: serverCommand.Process.Pid, LoadedBuild: hex.EncodeToString(loadedHash[:])}
	if !strings.HasSuffix(session.InitializeResult().ServerInfo.Version, "+"+before.LoadedBuild[:12]) {
		t.Fatal("MCP initialization lost the loaded build identity")
	}
	// Atomic replacement is how Go installs a rebuilt binary. Appending fixture
	// bytes gives a distinct installed hash while the existing executable image
	// and its MCP connection remain alive. The replacement is never executed.
	newPath := copyPath + ".new"
	if err := os.WriteFile(newPath, append(bytesOnDisk, []byte("\nupgrade fixture\n")...), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(newPath, copyPath); err != nil {
		t.Fatal(err)
	}
	after := call()
	if after == nil || !after.NeedsRestart || after.LoadedBuild != before.LoadedBuild || after.PID != before.PID || after.DiskBuild == before.LoadedBuild {
		t.Fatalf("old process relabeled itself after upgrade: before=%+v after=%+v", before, after)
	}
	out := doctorJSON(ctx, t, binary, state)
	if len(out) == 0 {
		t.Fatal("the doctor printed no report")
	}
	var report struct {
		Runtimes []bus.RuntimeInfo `json:"runtimes"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Runtimes) != 1 || report.Runtimes[0].PID != before.PID || !report.Runtimes[0].NeedsRestart || len(report.Runtimes[0].Actors) != 1 || report.Runtimes[0].Actors[0] != actor.ID {
		t.Fatalf("doctor lost MCP runtime association: %+v", report.Runtimes)
	}
	if strings.Contains(string(out), key) || strings.Contains(string(out), actor.KeyHash) {
		t.Fatal("doctor leaked capability data")
	}
	for _, dry := range []bool{true, false} {
		args := []string{"--state", state, "prune", "--json", "--session", actor.ID}
		if dry {
			args = append(args, "--dry-run")
		}
		out, err := exec.CommandContext(ctx, binary, args...).Output()
		if err != nil {
			t.Fatal(err)
		}
		var report bus.PruneReport
		if err := json.Unmarshal(out, &report); err != nil || len(report.Sessions) != 1 || report.DryRun != dry {
			t.Fatalf("bad CLI prune report: %s %v", out, err)
		}
		items, err := store.List()
		if err != nil || (dry && len(items) != 1) || (!dry && len(items) != 0) {
			t.Fatal("CLI prune did not respect preview/apply", err)
		}
	}
}

func TestBinarySTDIOAndCursorHook(t *testing.T) {
	binary := os.Getenv("ZALKI_TEST_BINARY")
	if binary == "" {
		t.Skip("set ZALKI_TEST_BINARY to exercise the built binary over stdio")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "state")
	store := bus.StoreAt(dir, bus.WithRegistry(adapters.Builtin()))
	cursorConfig := filepath.Join(t.TempDir(), "cursor")
	t.Setenv("CURSOR_CONFIG_DIR", cursorConfig)
	from, key, to, toKey := registerPair(t, store, "cursor", "00000000-0000-4000-8000-000000000001", "cursor", "00000000-0000-4000-8000-000000000002")
	// Exercise native-name discovery and resolution through the actual stdio
	// transport, not just a direct Store call. No provider process is contacted.
	metadata := filepath.Join(cursorConfig, "chats", "fixture", "00000000-0000-4000-8000-000000000002", "meta.json")
	if err := os.MkdirAll(filepath.Dir(metadata), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metadata, []byte(`{"schemaVersion":1,"title":"fixture receiver"}`), 0600); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "zalki-binary-test", Version: "0"}, nil)
	command := exec.CommandContext(ctx, binary, "--state", dir, "mcp")
	// The sender MCP intentionally lacks the receiver's config environment.
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	id := "00000000-0000-4000-8000-000000000003"
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{
		"actor": from.ID, "capability": key, "to": "cursor:fixture receiver", "message_id": id, "body": "fixture peer note",
	}})
	if err != nil || result.IsError {
		t.Fatalf("%+v %v", result, err)
	}
	assertBinarySendWaitNote(t, result)
	items, err := historyForQueryTest(store, to.ID, toKey)
	if err != nil || len(items) != 1 || items[0].Status != "pending_next_activity" || items[0].To != to.ID || items[0].RequestedTo != "cursor:fixture receiver" {
		t.Fatalf("%+v %v", items, err)
	}
	read := func(actor, capability string, history bool) []DeliveryView {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_messages", Arguments: map[string]any{
			"actor": actor, "capability": capability, "history": history,
		}})
		if err != nil || result.IsError {
			t.Fatalf("inbox failed: %+v %v", result, err)
		}
		encoded, _ := json.Marshal(result.StructuredContent)
		var value struct {
			Data MessagePage `json:"data"`
		}
		if err := json.Unmarshal(encoded, &value); err != nil {
			t.Fatal(err)
		}
		for _, hidden := range []string{"target_generation", "requested_to", "receipt", "runtime"} {
			if bytes.Contains(encoded, []byte(`"`+hidden+`"`)) {
				t.Fatalf("inbox repeated internal metadata: %s", encoded)
			}
		}
		return value.Data.Messages
	}
	if inbox := read(to.ID, toKey, false); len(inbox) != 1 || inbox[0].ID != id || inbox[0].Body != "fixture peer note" {
		t.Fatal("unread inbox lost the incoming body")
	}
	if len(read(from.ID, key, false)) != 0 || len(read(from.ID, key, true)) != 1 {
		t.Fatal("sent history leaked into the default inbox or explicit history was lost")
	}
	hook := exec.CommandContext(ctx, binary, "--state", dir, "hook", "--agent", "cursor")
	hook.Stdin = bytes.NewBufferString(`{"conversation_id":"00000000-0000-4000-8000-000000000002","hook_event_name":"postToolUse"}`)
	out, err := hook.Output()
	if err != nil {
		t.Fatal(err)
	}
	var contextOutput map[string]string
	if err := json.Unmarshal(out, &contextOutput); err != nil {
		t.Fatal(err)
	}
	if contextOutput["additional_context"] == "" {
		t.Fatalf("missing hook context: %s", out)
	}
	// The trusted hook reissues only this receiver's capability during recovery.
	// The receiving model gets it in its private additional context.
	match := regexp.MustCompile(`refreshed private capability is ([a-f0-9-]+);`).FindStringSubmatch(contextOutput["additional_context"])
	if len(match) != 2 {
		t.Fatal("missing recovery credentials in receiver hook context")
	}
	toKey = match[1]
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "ack_message", Arguments: map[string]any{
		"actor": to.ID, "capability": toKey, "message_id": id,
	}})
	if err != nil || result.IsError {
		t.Fatalf("%+v %v", result, err)
	}
	items, err = historyForQueryTest(store, to.ID, toKey)
	if err != nil || len(items) != 1 || items[0].AcknowledgedAt == "" {
		t.Fatalf("ACK lost receipt or generated another message: %+v %v", items, err)
	}
	ackJSON, _ := json.Marshal(result.StructuredContent)
	var ack struct {
		Data DeliveryReceipt `json:"data"`
	}
	if err := json.Unmarshal(ackJSON, &ack); err != nil || !ack.Data.Acknowledged || ack.Data.State != stateRead || bytes.Contains(ackJSON, []byte(`"status"`)) || bytes.Contains(ackJSON, []byte("fixture peer note")) || bytes.Contains(ackJSON, []byte(`"runtime"`)) {
		t.Fatalf("ACK did not return a compact local receipt: %s %v", ackJSON, err)
	}
	if len(read(to.ID, toKey, false)) != 0 || len(read(to.ID, toKey, true)) != 1 {
		t.Fatal("acknowledged message repeated in inbox or disappeared from history")
	}
	for _, limit := range []int{0, -1, 101} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_messages", Arguments: map[string]any{
			"actor": to.ID, "capability": toKey, "limit": limit,
		}})
		if err != nil || !result.IsError {
			t.Fatal("SDK accepted invalid inbox limit", err)
		}
	}
	var replyID string
	wantNotes := []string{
		"The chat has no active listener. The message waits for its next step.",
		"The message waits for the chat's next step.",
	}
	for _, wantNote := range wantNotes {
		result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "reply_message", Arguments: map[string]any{
			"actor": to.ID, "capability": toKey, "message_id": id, "body": "fixture reply",
		}})
		if err != nil || result.IsError {
			t.Fatalf("reply failed: %+v %v", result, err)
		}
		encoded, _ := json.Marshal(result.StructuredContent)
		var value struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(encoded, &value); err != nil || !isQueuedReplyReceipt(value.Data, from.ID) || value.Data["status"] != nil || value.Data["acknowledged"] != false || value.Data["note"] != wantNote {
			t.Fatalf("reply must return a compact outgoing receipt: %s %v", encoded, err)
		}
		currentID, ok := value.Data["id"].(string)
		if !ok || (replyID != "" && replyID != currentID) {
			t.Fatal("reply retry changed its identity")
		}
		replyID = currentID
	}
	history, err := historyForQueryTest(store, from.ID, key)
	if err != nil || len(history) != 2 {
		t.Fatalf("reply retry duplicated the outgoing message: %+v %v", history, err)
	}
	var found bool
	for _, msg := range history {
		if msg.ID == replyID && msg.From == to.ID && msg.To == from.ID && msg.ReplyTo == id && msg.Body == "fixture reply" {
			found = true
		}
	}
	if !found {
		t.Fatal("reply lost its exact routing or correlation")
	}
}

func assertBinarySendWaitNote(t *testing.T, result *mcp.CallToolResult) {
	t.Helper()
	encoded, err := json.Marshal(result.StructuredContent)
	var value Output[DeliveryReceipt]
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &value); err != nil {
		t.Fatal(err)
	}
	const note = "The chat has no active listener. The message waits for its next step."
	if got := value.Data; got.State != stateQueued || got.Acknowledged || got.Note != note {
		t.Fatalf("send must return an unacknowledged queued receipt with the listener note: %+v", got)
	}
}

func assertAgentOutputSchema(t *testing.T, description string, encoded []byte) {
	t.Helper()
	for _, guidance := range []string{"Omitted state means ready", "Missing liveness means Zalki cannot tell", "idle_wake:false", "task: self-claimed"} {
		if !strings.Contains(description, guidance) {
			t.Fatalf("discovery omitted default guidance %q", guidance)
		}
	}
	for _, field := range []string{"id", "name", "self", "cwd", "updated_at", "idle_wake", "approval_since", "state", "liveness", "task"} {
		if !bytes.Contains(encoded, []byte(`"`+field+`"`)) {
			t.Fatalf("discovery schema lost field %s", field)
		}
	}
	for _, private := range []string{"adapter_state", "native_id", "key_hash", "endpoint", "native_config_dir"} {
		if bytes.Contains(encoded, []byte(`"`+private+`"`)) {
			t.Fatalf("discovery schema exposes internal field %s", private)
		}
	}
	for _, detail := range []string{"kind", "delivery", "experimental", "approval_held", "receive", "busy_delivery", "inbox", "lifecycle_hooks", "hook_delivery", "requires_listener", "requires_endpoint"} {
		if bytes.Contains(encoded, []byte(`"`+detail+`"`)) {
			t.Fatalf("discovery schema repeats transport/setup detail %s", detail)
		}
	}
}
