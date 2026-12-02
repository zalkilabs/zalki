package cursor

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestCursorSocketHonorsContext(t *testing.T) {
	for _, mode := range []string{"cancel after hint", "caller deadline", "already canceled"} {
		t.Run(mode, func(t *testing.T) {
			listener, endpoint := listenCursorSocket(t)
			generation := model.NewUUID()
			target := model.Session{Kind: "cursor", Generation: generation, Listener: &model.ListenerLease{ID: model.NewUUID(), Generation: generation, Endpoint: *endpoint}}
			ctx, cancel := context.WithCancel(context.Background())
			if mode == "caller deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
			}
			defer cancel()
			if mode == "already canceled" {
				cancel()
				receipt := (Adapter{}).Deliver(ctx, model.Message{ID: model.NewUUID()}, target)
				if receipt.Status != model.StatusPendingActivity {
					t.Fatalf("unsent hint became uncertain: %+v", receipt)
				}
				assertNoSocketConnection(t, listener)
				return
			}
			result := make(chan model.Receipt, 1)
			go func() { result <- (Adapter{}).Deliver(ctx, model.Message{ID: model.NewUUID()}, target) }()
			conn, err := listener.AcceptUnix()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			var hint wakeHint
			if err := json.NewDecoder(conn).Decode(&hint); err != nil {
				t.Fatal("sender did not write the hint", err)
			}
			// Keep the connection open without echoing; only context can unblock
			// the sender before its existing three-second transport timeout.
			if mode == "cancel after hint" {
				cancel()
			}
			select {
			case receipt := <-result:
				if receipt.Status != model.StatusWakeUncertain || receipt.Error == "" {
					t.Fatalf("canceled written hint lost uncertainty: %+v", receipt)
				}
				assertCursorCancellationCause(t, mode, receipt.Cause())
			case <-time.After(10 * time.Second):
				t.Fatal("socket I/O ignored caller cancellation/deadline")
			}
		})
	}
}

func assertCursorCancellationCause(t *testing.T, mode string, cause error) {
	t.Helper()
	if mode == "cancel after hint" && !errors.Is(cause, net.ErrClosed) {
		t.Fatalf("canceling the caller did not close the socket: %v", cause)
	}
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
