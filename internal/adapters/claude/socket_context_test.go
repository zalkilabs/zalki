package claude

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestClaudeWriteHonorsContext(t *testing.T) {
	for _, mode := range []string{"cancel after partial write", "caller deadline", "already canceled"} {
		t.Run(mode, func(t *testing.T) {
			// A pipe gives deterministic backpressure even when a native Unix
			// socket can buffer the entire bounded Claude frame in one write.
			client, server := net.Pipe()
			defer client.Close()
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			if mode == "caller deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
			}
			defer cancel()
			if mode == "already canceled" {
				cancel()
				receipt := writeClaudeFrame(ctx, client, []byte("unsent"))
				if receipt.Status != model.StatusNotSent {
					t.Fatalf("cancellation before writing was not safely unsent: %+v", receipt)
				}
				return
			}
			result := make(chan model.Receipt, 1)
			go func() { result <- writeClaudeFrame(ctx, client, []byte("partially written frame\n")) }()
			if err := server.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(server, make([]byte, 1)); err != nil {
				t.Fatal("sender did not start writing", err)
			}
			if mode == "cancel after partial write" {
				cancel()
			}
			select {
			case receipt := <-result:
				if receipt.Status != model.StatusUnknownWrite || receipt.Error == "" {
					t.Fatalf("canceled partial write was not uncertain: %+v", receipt)
				}
				assertClaudeCancellationCause(t, mode, receipt.Cause())
			case <-time.After(10 * time.Second):
				t.Fatal("Claude write ignored caller cancellation/deadline")
			}
		})
	}
}

func assertClaudeCancellationCause(t *testing.T, mode string, cause error) {
	t.Helper()
	if mode == "cancel after partial write" && !errors.Is(cause, io.ErrClosedPipe) {
		t.Fatalf("canceling the caller did not close the write pipe: %v", cause)
	}
}

func TestClaudeCanceledBeforeDialDoesNotSend(t *testing.T) {
	listener, endpoint := listenClaudeSocket(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	receipt := (Adapter{}).Deliver(ctx, model.Message{ID: model.NewUUID(), Body: "unsent"}, model.Session{Endpoint: endpoint})
	if receipt.Status != model.StatusNotSent {
		t.Fatalf("cancellation before connection was not safely unsent: %+v", receipt)
	}
	assertNoSocketConnection(t, listener)
}

func assertNoSocketConnection(t *testing.T, listener *net.UnixListener) {
	t.Helper()
	if err := listener.SetDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err == nil {
		conn.Close()
		t.Fatal("canceled delivery still connected")
	}
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatal("failed to observe socket", err)
	}
}
