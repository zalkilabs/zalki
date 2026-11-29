// Package wakelisten is the wake hint protocol that adapters share: a sender
// writes one Hint to a listener's private Unix socket, the listener checks it
// against its core lease, runs the adapter's wake action for a message that is
// still unread, and echoes the hint back. Peer text and credentials never enter
// this wire contract; the hint holds a message ID and a registration generation.
package wakelisten

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/internal/socketio"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// Hint binds a listener notification to a message and a receiving registration.
type Hint struct {
	MessageID  string `json:"message_id"`
	Generation string `json:"generation"`
}

// Lease is the part of a core listener lease that hint handling uses.
type Lease interface {
	Generation() string
	ValidateDelivery(messageID string) (acknowledged bool, err error)
	WakeEmitted(messageID string)
}

const (
	hintDeadline = 3 * time.Second
	maxHintBytes = 4096
)

// Open makes a private directory under /tmp, and in it a Unix socket that only
// the user can use. The path stays below macOS's Unix-socket path limit,
// independent of long home or TMPDIR paths. The caller closes the listener and
// calls cleanup, which removes only this directory.
func Open(prefix string) (listener *net.UnixListener, cleanup func(), err error) {
	dir, err := os.MkdirTemp("/tmp", prefix)
	if err != nil {
		return nil, nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "inbox.sock"), Net: "unix"})
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	if err := os.Chmod(listener.Addr().String(), 0600); err != nil {
		_ = listener.Close()
		cleanup()
		return nil, nil, err
	}
	return listener, cleanup, nil
}

// Serve accepts hints until ctx ends, and closes the listener then. It returns nil after cancellation. A hint
// that fails validation is passed to reject and never ends the listener; an
// error for which fatal returns true does.
func Serve(ctx context.Context, listener *net.UnixListener, lease Lease, label string, wake func(messageID string) error, fatal func(error) bool, reject func(error)) error {
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		err = Consume(conn, lease, label, wake)
		_ = conn.Close() // The wake attempt has already completed.
		if err != nil && fatal(err) {
			return err
		}
		if err != nil {
			reject(err)
		}
	}
}

// Consume reads one hint from conn and checks it: the generation must be the
// lease's, and the message must be pending for this recipient. For a message that
// is not yet acknowledged it runs wake, records the wake on the lease, and then
// echoes the hint to the sender. label names the client in errors.
func Consume(conn net.Conn, lease Lease, label string, wake func(messageID string) error) error {
	if err := conn.SetDeadline(time.Now().Add(hintDeadline)); err != nil {
		return err
	}
	var hint Hint
	if err := json.NewDecoder(io.LimitReader(conn, maxHintBytes)).Decode(&hint); err != nil {
		return err
	}
	if hint.Generation != lease.Generation() {
		return fmt.Errorf("stale %s wake generation", label)
	}
	acknowledged, err := lease.ValidateDelivery(hint.MessageID)
	if err != nil {
		return err
	}
	if !acknowledged {
		if err := wake(hint.MessageID); err != nil {
			return err
		}
		lease.WakeEmitted(hint.MessageID)
	}
	return json.NewEncoder(conn).Encode(hint)
}

// Signal writes a hint to the listener at the target's endpoint and waits for
// its echo. label names the listener in the receipt's error text. The receipt
// is wake_written only when the listener echoed the same hint; a failure before
// the hint was written leaves pending_next_activity, and one after it
// wake_hint_uncertain.
func Signal(ctx context.Context, hint Hint, target model.Session, label string) model.Receipt {
	receipt := model.NewReceipt(model.StatusPendingActivity)
	fail := func(prefix string, err error) model.Receipt {
		receipt.Error = prefix + err.Error()
		return receipt.WithCause(err)
	}
	endpoint := &target.Listener.Endpoint
	if err := agent.CheckEndpoint(endpoint); err != nil {
		return fail(label+" unavailable: ", err)
	}
	conn, err := (&net.Dialer{Timeout: hintDeadline}).DialContext(ctx, "unix", endpoint.Path)
	if err != nil {
		return fail(label+" unavailable: ", err)
	}
	defer conn.Close() //nolint:errcheck // The wake receipt is determined before connection cleanup.
	if err := agent.CheckEndpoint(endpoint); err != nil {
		return fail("", err)
	}
	release, err := socketio.BindContext(ctx, conn, hintDeadline)
	if err != nil {
		return fail("", err)
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return fail("", err)
	}
	receipt.Status = model.StatusWakeUncertain
	if err := json.NewEncoder(conn).Encode(hint); err != nil {
		return fail("", err)
	}
	var response Hint
	if err := json.NewDecoder(io.LimitReader(conn, maxHintBytes)).Decode(&response); err != nil {
		return fail("", err)
	}
	if response != hint {
		receipt.Error = label + " returned a different message identity"
		return receipt
	}
	receipt.At, receipt.Status = model.NewReceipt(model.StatusWakeWritten).At, model.StatusWakeWritten
	return receipt
}
