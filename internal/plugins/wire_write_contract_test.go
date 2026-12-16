package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type frameWriteObservation struct {
	raw   []byte
	calls int
	mode  string
	cause error
}

func (w *frameWriteObservation) Write(raw []byte) (int, error) {
	w.calls++
	w.raw = append(w.raw, raw...)
	n := len(raw)
	if w.mode == "short" {
		n /= 2
	}
	if w.mode == "zero" {
		n = 0
	}
	return n, w.cause
}

type frameMarshalResult struct {
	raw   []byte
	cause error
}

func (v frameMarshalResult) MarshalJSON() ([]byte, error) { return v.raw, v.cause }

type frameWriteContract struct {
	name, mode, failure string
	value               any
	want                string
	cause               error
}

func TestBoundedFrameWriterPreservesBytesLimitsAndErrors(t *testing.T) {
	for _, tc := range frameWriteContracts() {
		t.Run(tc.name, func(t *testing.T) { checkFrameWriteContract(t, tc) })
	}
}

func frameWriteContracts() []frameWriteContract {
	const tiny = "{\"ack\":\"ok\"}\n"
	value := map[string]string{"ack": "ok"}
	cause := errors.New("writer sentinel")
	marshalCause := errors.New("marshal sentinel")
	body := strings.Repeat("x", maxFrame-3)
	escaped := strings.Repeat("<", (maxFrame-3)/6) + strings.Repeat("x", (maxFrame-3)%6)
	escapedWire := strings.Repeat("\\u003c", (maxFrame-3)/6) + strings.Repeat("x", (maxFrame-3)%6)
	return []frameWriteContract{
		{name: "nil", value: nil, want: "null\n"},
		{name: "hello", value: map[string]any{"hello": map[string]string{"wire": wireName}}, want: "{\"hello\":{\"wire\":\"zalki-plugin/1\"}}\n"},
		{name: "escaping", value: "<>&\n雪", want: "\"\\u003c\\u003e\\u0026\\n雪\"\n"},
		{name: "custom-marshaler", value: frameMarshalResult{raw: []byte(`{ "ok" : true }`)}, want: "{\"ok\":true}\n"},
		{name: "unsupported", value: make(chan int), failure: "unsupported"},
		{name: "marshal-error", value: frameMarshalResult{cause: marshalCause}, cause: marshalCause, failure: "marshal"},
		{name: "exact-bound", value: body, want: "\"" + body + "\"\n"},
		{name: "above-bound", value: body + "x", failure: "size"},
		{name: "escaped-exact-bound", value: escaped, want: "\"" + escapedWire + "\"\n"},
		{name: "escaped-above-bound", value: escaped + "x", failure: "size"},
		{name: "short", value: value, want: tiny, mode: "short", failure: "short"},
		{name: "zero", value: value, want: tiny, mode: "zero", failure: "short"},
		{name: "full-with-error", value: value, want: tiny, cause: cause, failure: "cause"},
		{name: "partial-with-error", value: value, want: tiny, mode: "short", cause: cause, failure: "cause"},
	}
}

func checkFrameWriteContract(t *testing.T, tc frameWriteContract) {
	t.Helper()
	writer := &frameWriteObservation{mode: tc.mode}
	if tc.failure == "cause" {
		writer.cause = tc.cause
	}
	err := writeFrame(writer, tc.value)
	checkFrameContractError(t, tc, err)
	wantCalls := 1
	if tc.failure == "unsupported" || tc.failure == "marshal" || tc.failure == "size" {
		wantCalls = 0
	}
	if writer.calls != wantCalls || string(writer.raw) != tc.want {
		t.Fatalf("write contract: calls=%d bytes=%d, want calls=%d bytes=%d", writer.calls, len(writer.raw), wantCalls, len(tc.want))
	}
	t.Logf("calls=%d bytes=%d error=%T:%v", writer.calls, len(writer.raw), err, err)
}

func checkFrameContractError(t *testing.T, tc frameWriteContract, err error) {
	t.Helper()
	var unsupported *json.UnsupportedTypeError
	var marshal *json.MarshalerError
	valid := map[string]bool{
		"":            err == nil,
		"unsupported": errors.As(err, &unsupported),
		"marshal":     errors.As(err, &marshal) && errors.Is(err, tc.cause),
		"size":        err != nil && err.Error() == "plugin frame exceeds 64KiB",
		"short":       sameFrameError(err, io.ErrShortWrite),
		"cause":       sameFrameError(err, tc.cause),
	}
	if !valid[tc.failure] {
		t.Fatalf("error contract: got %T:%v, want %s", err, err, tc.failure)
	}
}

func sameFrameError(err, want error) bool {
	// These original errors.New sentinels must retain their concrete type too.
	return errors.Is(err, want) && reflect.TypeOf(err) == reflect.TypeOf(want)
}

type replyWriteContract struct {
	broken                        bool
	name, failure                 string
	canceled, closed, probe, slow bool
	value                         any
	want                          string
}

func TestV2ReplyWriterPreservesFailureAndDeadlineOrder(t *testing.T) {
	value := map[string]bool{"ok": true}
	for _, tc := range []replyWriteContract{
		{name: "success", value: value, want: "{\"ok\":true}\n"},
		{name: "canceled-but-writable-success", value: value, canceled: true, want: "{\"ok\":true}\n"},
		{name: "closed-pipe", value: value, closed: true, failure: "generic"},
		{name: "canceled-closed-pipe", value: value, canceled: true, closed: true, failure: "canceled"},
		{name: "broken-pipe-write", value: value, broken: true, failure: "generic"},
		{name: "canceled-broken-pipe-write", value: value, canceled: true, broken: true, failure: "canceled"},
		{name: "marshal-refusal", value: make(chan int), probe: true, failure: "generic"},
		{name: "canceled-marshal-refusal", value: make(chan int), canceled: true, probe: true, failure: "canceled"},
		{name: "oversize-refusal", value: strings.Repeat("x", maxFrame), probe: true, failure: "generic"},
		{name: "canceled-oversize-refusal", value: strings.Repeat("x", maxFrame), canceled: true, probe: true, failure: "canceled"},
		{name: "expired-deadline-slow-marshal", slow: true, want: "{\"ok\":true}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkReplyWriteContract(t, tc) })
	}
}

type framePipeResult struct {
	raw []byte
	err error
}

func frameContractPipe(t *testing.T) (*os.File, *os.File, <-chan framePipeResult) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close(); _ = reader.Close() })
	if err := reader.SetReadDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan framePipeResult, 1)
	ready := make(chan struct{})
	go func() {
		close(ready)
		raw, err := io.ReadAll(reader)
		done <- framePipeResult{raw, err}
	}()
	<-ready
	return reader, writer, done
}

func checkReplyWriteContract(t *testing.T, tc replyWriteContract) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	t.Cleanup(cancel)
	reader, writer, received := frameContractPipe(t)
	if tc.canceled {
		cancel()
	}
	if tc.closed {
		_ = writer.Close()
	}
	if tc.broken {
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if tc.probe || tc.slow {
		if err := writer.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	host := &v2Host{ctx: ctx, child: &child{parent: ctx, input: writer}}
	var err error
	if tc.slow {
		err = slowFrameMarshalWrite(t, ctx, host)
	} else {
		err = host.write(tc.value)
	}
	checkReplyContractError(t, tc.failure, err)
	if tc.probe {
		n, probeErr := writer.Write([]byte("probe"))
		if n != 0 || !errors.Is(probeErr, os.ErrDeadlineExceeded) {
			t.Fatal("encode refusal changed the expired deadline", n, probeErr)
		}
	}
	_ = writer.Close()
	checkFramePipeResult(t, received, tc)
	t.Logf("error=%T:%v", err, err)
}

func checkReplyContractError(t *testing.T, kind string, err error) {
	t.Helper()
	valid := map[string]bool{
		"":         err == nil,
		"generic":  err != nil && err.Error() == "plugin v2 failed",
		"canceled": sameFrameError(err, context.Canceled),
	}
	if !valid[kind] {
		t.Fatalf("reply error: %T:%v, want %s", err, err, kind)
	}
}

func checkFramePipeResult(t *testing.T, received <-chan framePipeResult, tc replyWriteContract) {
	t.Helper()
	select {
	case result := <-received:
		validRead := result.err == nil
		if tc.broken {
			validRead = errors.Is(result.err, os.ErrClosed)
		}
		if !validRead || !bytes.Equal(result.raw, []byte(tc.want)) {
			t.Fatalf("reply bytes: got %q (%v), want %q", result.raw, result.err, tc.want)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("frame reader did not exit")
	}
}

type pausedFrameMarshal struct {
	ctx     context.Context
	entered chan struct{}
	release chan struct{}
}

func (v pausedFrameMarshal) MarshalJSON() ([]byte, error) {
	close(v.entered)
	select {
	case <-v.release:
		return []byte(`{"ok":true}`), nil
	case <-v.ctx.Done():
		return nil, v.ctx.Err()
	}
}

func slowFrameMarshalWrite(t *testing.T, ctx context.Context, host *v2Host) error {
	t.Helper()
	value := pausedFrameMarshal{ctx: ctx, entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- host.write(value) }()
	select {
	case <-value.entered:
	case <-ctx.Done():
		t.Fatal("marshal did not start")
	}
	timer := time.NewTimer(1100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		close(value.release)
	case <-ctx.Done():
		t.Fatal("marshal wait exceeded its bounded context")
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal("reply did not finish after marshaling")
		return ctx.Err()
	}
}
