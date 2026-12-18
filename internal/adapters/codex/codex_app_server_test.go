package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestCodexVersionGate(t *testing.T) {
	for _, test := range []struct {
		agent string
		ok    bool
	}{
		{"codex/0.164.0", true},
		{"codex/0.164.1 (macos)", true},
		{"codex/0.163.9", false},
		{"codex/0.164.0-rc.1", true},
		{"", false},
		{"codex", false},
	} {
		if codexVersionAtLeast(test.agent, codexToolOutputVersion) != test.ok {
			t.Fatalf("version %q accepted=%v", test.agent, !test.ok)
		}
	}
}

func TestCodexControlSocketAdvertisesDirectDelivery(t *testing.T) {
	root, listener := listenCodexControl(t)
	defer listener.Close()
	target := model.Session{Kind: "codex", NativeConfigDir: root}
	capabilities := New(true, "fixture.json").ReceiveCapabilities(target)
	if capabilities.Delivery != "app_server_unverified_or_queue" || capabilities.BusyDelivery != model.DeliveryNextTurn || !capabilities.IdleWake {
		t.Fatalf("socket was not advertised: %+v", capabilities)
	}
	var host agent.HealthHost
	health, listenerHealth := New(true, "fixture.json").Health(host, target)
	if health != "app_server_socket_present" || listenerHealth != "" {
		t.Fatalf("doctor health = %q %q", health, listenerHealth)
	}
	socketPath := filepath.Join(root, "daemon", "control.sock")
	if err := os.Chmod(socketPath, 0666); err != nil {
		t.Fatal(err)
	}
	if got := New(true, "fixture.json").ReceiveCapabilities(target); got.Delivery != "native_queue_next_turn" {
		t.Fatalf("group-accessible socket stayed eligible: %+v", got)
	}
	if err := os.Chmod(socketPath, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, codexControlDirName), 0755); err != nil {
		t.Fatal(err)
	}
	capabilities = New(true, "fixture.json").ReceiveCapabilities(target)
	if capabilities.Delivery != "native_queue_next_turn" || capabilities.BusyDelivery != model.DeliveryNextTurn {
		t.Fatalf("public control directory stayed eligible: %+v", capabilities)
	}
	health, _ = New(true, "fixture.json").Health(host, target)
	if health != "native_queue_only" {
		t.Fatal(health)
	}
}

func TestCodexAppServerReportsTheInjectedClientVersion(t *testing.T) {
	for _, version := range []string{"9.8.7", ""} {
		root, listener := listenCodexControl(t)
		thread := model.NewUUID()
		calls := serveFakeCodex(t, listener, fakeCodex{Home: root, Thread: thread, Mode: "idle"})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		msg := model.Message{ID: model.NewUUID(), From: "cursor:" + model.NewUUID(), To: "codex:" + thread, Body: "hello", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		receipt := New(false, "fixture.json").WithClientVersion(version).deliverCodex(ctx, msg, model.Session{Kind: "codex", ID: msg.To, NativeID: thread, NativeConfigDir: root})
		cancel()
		listener.Close()
		if receipt.Status != model.StatusSubmitted {
			t.Fatalf("status = %s", receipt.Status)
		}
		info, _ := receiveCodexSubmission(t, calls).initial["clientInfo"].(map[string]any)
		if info["name"] != "zalki" || info["version"] != version {
			t.Fatalf("clientInfo = %v, want zalki %q", info, version)
		}
	}
}

func TestCodexAppServerDeliveryModes(t *testing.T) {
	for _, mode := range []string{"idle", "busy", "paged", "not-loaded", "identity", "home", "old", "approval", "method-missing", "invalid-params", "internal", "malformed", "approval-rpc", "unsupported", "closed", "hang", "dropped"} {
		t.Run(mode, func(t *testing.T) {
			root, listener := listenCodexControl(t)
			defer listener.Close()
			thread := model.NewUUID()
			body := "deliver this exact body"
			marker := queueSpy(t)
			// Fallback modes spawn the native queue path, which is slow under a
			// loaded full race; 30 s matches production codex delivery.
			ctx, startDeadline := hangDeadline(t, 400*time.Millisecond)
			spec := fakeCodex{Home: root, Thread: thread, Mode: mode}
			if mode == "hang" {
				spec.OnTurnStart = startDeadline
			}
			calls := serveFakeCodex(t, listener, spec)
			msg := model.Message{ID: model.NewUUID(), From: "cursor:" + model.NewUUID(), FromLabel: "Cursor", FromName: "Review", To: "codex:" + thread, Body: body, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			receipt := New(true, "fixture.json").deliverCodex(ctx, msg, model.Session{Kind: "codex", ID: msg.To, NativeID: thread, NativeConfigDir: root})
			if strings.Contains(receipt.Output+receipt.Error, body) {
				t.Fatal("receipt exposed the message body")
			}
			queued := queueMarked(t, marker)
			switch mode {
			case "idle", "paged":
				if receipt.Status != model.StatusSubmitted || receipt.Output != "started_idle_turn" || queued {
					t.Fatalf("status=%s output=%s queued=%v", receipt.Status, receipt.Output, queued)
				}
			case "busy":
				if receipt.Status != model.StatusSubmitted || receipt.Output != "joined_active_turn" || queued {
					t.Fatalf("status=%s output=%s queued=%v", receipt.Status, receipt.Output, queued)
				}
			case "approval", "approval-rpc":
				if receipt.Status != model.StatusApprovalBlocked || queued {
					t.Fatalf("status=%s queued=%v", receipt.Status, queued)
				}
			case "hang":
				if receipt.Status != model.StatusUnknownTimeout || queued {
					t.Fatalf("status=%s queued=%v", receipt.Status, queued)
				}
			case "dropped", "internal", "malformed":
				if receipt.Status != model.StatusUnknownWrite || queued {
					t.Fatalf("status=%s queued=%v", receipt.Status, queued)
				}
			case "method-missing", "invalid-params":
				if receipt.Status != model.StatusSubmitted || !queued {
					t.Fatalf("status=%s queued=%v", receipt.Status, queued)
				}
			default:
				if receipt.Status != model.StatusSubmitted || !queued {
					t.Fatalf("status=%s queued=%v", receipt.Status, queued)
				}
			}
			switch mode {
			case "idle", "paged", "busy":
				verified := New(true, "fixture.json").ReceiveCapabilities(model.Session{Kind: "codex", NativeConfigDir: root})
				if verified.Delivery != "app_server_tool_output" || verified.BusyDelivery != model.DeliveryBetweenTools {
					t.Fatalf("verified server was not advertised: %+v", verified)
				}
			case "old", "home", "method-missing", "invalid-params":
				unsupported := New(true, "fixture.json").ReceiveCapabilities(model.Session{Kind: "codex", NativeConfigDir: root})
				if unsupported.Delivery != "native_queue_next_turn" || unsupported.BusyDelivery != model.DeliveryNextTurn {
					t.Fatalf("unusable server was advertised as direct delivery: %+v", unsupported)
				}
			}
			var seen observedCodex
			select {
			case seen = <-calls:
			case <-time.After(30 * time.Second):
				t.Fatal("app-server exchange did not finish")
			}
			if mode == "unsupported" || mode == "closed" {
				if len(seen.methods) != 0 {
					t.Fatalf("transport failure still exchanged methods: %v", seen.methods)
				}
				return
			}
			if len(seen.forbidden) != 0 {
				t.Fatalf("delivery used a session-changing method: %v", seen.forbidden)
			}
			switch mode {
			case "old", "home":
				if strings.Join(seen.methods, ",") != "initialize" {
					t.Fatal(seen.methods)
				}
			case "not-loaded":
				if strings.Join(seen.methods, ",") != "initialize,initialized,thread/loaded/list" {
					t.Fatal(seen.methods)
				}
			case "approval", "identity":
				if strings.Contains(strings.Join(seen.methods, ","), "turn/start") {
					t.Fatal(seen.methods)
				}
			default:
				if !strings.Contains(strings.Join(seen.methods, ","), "turn/start") {
					t.Fatal(seen.methods)
				}
				if seen.turn == nil {
					t.Fatal("missing turn/start")
				}
				for key := range seen.turn {
					switch key {
					case "threadId", "input", "toolOutput":
					default:
						t.Fatalf("turn/start changed session settings via %s", key)
					}
				}
				input, _ := seen.turn["input"].([]any)
				if len(input) != 0 {
					t.Fatal("turn/start included user input")
				}
				tool, _ := seen.turn["toolOutput"].(map[string]any)
				if tool["name"] != "zalki" || tool["namespace"] != "zalki" || tool["retain"] != true || !strings.Contains(tool["output"].(string), body) {
					t.Fatal("tool output lost its origin or body")
				}
			}
		})
	}
}

type fakeCodex struct {
	Home, Thread, Mode string
	ThreadStatus       string
	// LastTurn is the status of the newest turn that thread/turns/list names. Empty means no turn,
	// "none" makes the method fail, "broken" answers without a list.
	LastTurn string
	// TurnDone is when the newest turn completed, in Unix seconds. Zero means null.
	TurnDone       int64
	BeforeResponse func(string)
	CurrentMode    func() string
	// OnTurnStart runs when turn/start arrives, before the fake answers or hangs.
	OnTurnStart func()
	// Version is the server version in the initialize answer; empty means 0.164.0.
	Version string
	// ThreadList answers thread/list with the parameters of the request.
	ThreadList func(params map[string]any) codexFakeReply
}

// hangDeadline returns a context for a "hang" exchange and a function that
// starts its deadline. The context lasts 30 s at most. Once started, it ends
// after window and reports context.DeadlineExceeded, like a real deadline.
// Call the function when the fake receives turn/start: a deadline that starts
// earlier can pass before turn/start is written on a loaded machine, and the
// delivery is then correctly not_sent, not unknown_after_timeout.
func hangDeadline(t *testing.T, window time.Duration) (context.Context, func()) {
	t.Helper()
	inner, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	fired := &atomic.Bool{}
	return deadlineContext{Context: inner, fired: fired}, func() {
		time.AfterFunc(window, func() {
			fired.Store(true)
			cancel()
		})
	}
}

type deadlineContext struct {
	context.Context
	fired *atomic.Bool
}

func (c deadlineContext) Err() error {
	err := c.Context.Err()
	if err != nil && c.fired.Load() {
		return context.DeadlineExceeded
	}
	return err
}

type observedCodex struct {
	lists     []map[string]any // the parameters of each thread/list request
	methods   []string
	forbidden []string
	turn      map[string]any
	initial   map[string]any
}

func listenCodexControl(t *testing.T) (string, net.Listener) {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "zalki-codex-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	control := filepath.Join(root, codexControlDirName)
	runtime := filepath.Join(root, "daemon")
	if err := os.MkdirAll(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(control, 0700); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(runtime, "control.sock")
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socketPath)
	if errors.Is(err, syscall.EPERM) {
		t.Skip("execution sandbox blocks Unix socket bind")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(socketPath, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(socketPath, filepath.Join(control, codexSocketName)); err != nil {
		t.Fatal(err)
	}
	return root, listener
}

func queueSpy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + marker + "\"\nprintf '%s\\n' \"$CODEX_HOME\" >> \"" + marker + "\"\n"
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return marker
}

func queueMarked(t *testing.T, marker string) bool {
	t.Helper()
	info, err := os.Stat(marker)
	return err == nil && info.Size() > 0
}

func serveFakeCodex(t *testing.T, listener net.Listener, spec fakeCodex) <-chan observedCodex {
	t.Helper()
	done := make(chan observedCodex, 1)
	if spec.Mode == "closed" {
		listener.Close()
		done <- observedCodex{}
		return done
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done <- handleFakeCodex(w, r, spec)
	})}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })
	return done
}

func handleFakeCodex(w http.ResponseWriter, r *http.Request, spec fakeCodex) observedCodex {
	var seen observedCodex
	if spec.Mode == "unsupported" {
		http.Error(w, "no", http.StatusOK)
		return seen
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return seen
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	home := spec.Home
	if spec.Mode == "home" {
		home = filepath.Join(spec.Home, "other")
	}
	version := cmp.Or(spec.Version, "0.164.0")
	if spec.Mode == "old" {
		version = "0.163.0"
	}
	page := 0
	for {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := wsjson.Read(r.Context(), conn, &request); err != nil {
			return seen
		}
		if request.Method == "" {
			continue
		}
		seen.methods = append(seen.methods, request.Method)
		switch request.Method {
		case "initialize":
			seen.initial = request.Params
		case "thread/resume", "thread/start", "thread/fork", "turn/steer", "turn/interrupt":
			seen.forbidden = append(seen.forbidden, request.Method)
		}
		if len(request.ID) == 0 {
			continue
		}
		if request.Method == "turn/start" {
			seen.turn = request.Params
			if fakeTurnStart(spec) {
				return seen
			}
		}
		result := fakeCodexResult(spec, request.Method, home, version, &page)
		result = fakeThreadList(spec, request.Method, request.Params, &seen, result)
		response := struct {
			ID     json.RawMessage `json:"id"`
			Result any             `json:"result,omitempty"`
			Error  any             `json:"error,omitempty"`
		}{ID: request.ID, Result: result.result, Error: result.failure}
		if err := wsjson.Write(r.Context(), conn, response); err != nil {
			return seen
		}
	}
}

// fakeThreadList records the parameters of a thread/list request and, when the
// fake has an answer for it, replaces the reply.
func fakeThreadList(spec fakeCodex, method string, params map[string]any, seen *observedCodex, reply codexFakeReply) codexFakeReply {
	if method != "thread/list" {
		return reply
	}
	seen.lists = append(seen.lists, params)
	if spec.ThreadList != nil {
		return spec.ThreadList(params)
	}
	return reply
}

// fakeTurnStart reports whether the fake stops answering after turn/start.
func fakeTurnStart(spec fakeCodex) bool {
	if spec.OnTurnStart != nil {
		spec.OnTurnStart()
	}
	switch spec.Mode {
	case "dropped":
		return true
	case "hang":
		time.Sleep(2 * time.Second)
		return true
	}
	return false
}

type codexFakeReply struct {
	result  any
	failure any
}

func currentFakeCodex(spec fakeCodex) fakeCodex {
	if spec.CurrentMode != nil {
		spec.Mode = spec.CurrentMode()
	}
	return spec
}

func fakeCodexLoadedPage(spec fakeCodex, page *int) codexFakeReply {
	switch spec.Mode {
	case "not-loaded", "old", "home":
		return codexFakeReply{result: map[string]any{"data": []string{}}}
	case "missing-page-data":
		return codexFakeReply{result: map[string]any{}}
	case "empty-cursor":
		return codexFakeReply{result: map[string]any{"data": []string{spec.Thread}, "nextCursor": ""}}
	case "bad-id":
		return codexFakeReply{result: map[string]any{"data": []string{spec.Thread, "not-a-uuid"}}}
	case "empty-id":
		return codexFakeReply{result: map[string]any{"data": []string{""}}}
	case "upper-case-id":
		return codexFakeReply{result: map[string]any{"data": []string{strings.ToUpper(spec.Thread)}}}
	case "repeated-cursor":
		return codexFakeReply{result: map[string]any{"data": []string{}, "nextCursor": "more"}}
	case "capped-list":
		*page++
		return codexFakeReply{result: map[string]any{"data": []string{}, "nextCursor": strconv.Itoa(*page)}}
	case "paged":
		if *page == 0 {
			*page = 1
			return codexFakeReply{result: map[string]any{"data": []string{}, "nextCursor": "more"}}
		}
	}
	return codexFakeReply{result: map[string]any{"data": []string{spec.Thread}}}
}

// fakeCodexThread answers thread/read: the status named by spec.ThreadStatus, or the one the mode implies.
func fakeCodexThread(spec fakeCodex) codexFakeReply {
	id := spec.Thread
	status := map[string]any{"type": cmp.Or(spec.ThreadStatus, "idle")}
	switch spec.Mode {
	case "busy", "hang", "dropped":
		status = map[string]any{"type": "active", "activeFlags": []string{}}
	case "approval":
		status = map[string]any{"type": "active", "activeFlags": []string{"waitingOnApproval"}}
	case "identity":
		id = model.NewUUID()
	}
	return codexFakeReply{result: map[string]any{"thread": map[string]any{"id": id, "status": status}}}
}

// fakeCodexTurns answers thread/turns/list with the newest turn named by spec.LastTurn.
func fakeCodexTurns(spec fakeCodex) codexFakeReply {
	switch spec.LastTurn {
	case "":
		return codexFakeReply{result: map[string]any{"data": []any{}}}
	case "none":
		return codexFakeReply{failure: map[string]any{"code": -32601, "message": "method not found"}}
	case "broken":
		return codexFakeReply{result: map[string]any{}}
	}
	turn := map[string]any{"id": model.NewUUID(), "status": spec.LastTurn, "items": []any{}, "completedAt": nil}
	if spec.TurnDone != 0 {
		turn["completedAt"] = spec.TurnDone
	}
	return codexFakeReply{result: map[string]any{"data": []any{turn}}}
}

func fakeCodexResult(spec fakeCodex, method, home, version string, page *int) codexFakeReply {
	spec = currentFakeCodex(spec)
	if spec.BeforeResponse != nil {
		spec.BeforeResponse(method)
	}
	switch method {
	case "initialize":
		return codexFakeReply{result: map[string]any{"codexHome": home, "platformFamily": "unix", "platformOs": "macos", "userAgent": "codex/" + version}}
	case "thread/loaded/list":
		return fakeCodexLoadedPage(spec, page)
	case "thread/read":
		return fakeCodexThread(spec)
	case "thread/turns/list":
		return fakeCodexTurns(spec)
	case "turn/start":
		switch spec.Mode {
		case "empty-turn":
			return codexFakeReply{result: map[string]any{"turn": map[string]any{"id": ""}}}
		case "method-missing":
			return codexFakeReply{failure: map[string]any{"code": -32601, "message": "method not found"}}
		case "invalid-params":
			return codexFakeReply{failure: map[string]any{"code": -32602, "message": "invalid params"}}
		case "internal":
			return codexFakeReply{failure: map[string]any{"code": -32603, "message": "internal"}}
		case "malformed":
			return codexFakeReply{failure: "not-an-error-object"}
		case "approval-rpc":
			return codexFakeReply{failure: map[string]any{"code": -32000, "data": map[string]any{"waitingOnApproval": true}}}
		default:
			return codexFakeReply{result: map[string]any{"turn": map[string]any{"id": model.NewUUID(), "items": []any{}, "status": "inProgress"}}}
		}
	default:
		return codexFakeReply{failure: map[string]any{"code": -32601, "message": "method unavailable"}}
	}
}
