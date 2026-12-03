package cursor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"

	"github.com/zalkilabs/zalki/internal/adapters/internal/wakelisten"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// wakeHint binds a native listener notification to a message and receiving
// registration. Peer text and credentials never enter this wire contract.
type wakeHint = wakelisten.Hint

// deliveryLease is the part of a core listener lease that hint handling uses.
type deliveryLease interface {
	Generation() string
	ValidateDelivery(messageID string) (acknowledged bool, err error)
	WakeEmitted(messageID string)
}

// Listen runs the Cursor inbox listener with the standard endpoint inspection.
func (Adapter) Listen(ctx context.Context, acquire func(actor, key string) (agent.ListenerHandle, error), actor, key string, output io.Writer) error {
	return Listen(ctx, acquire, agent.InspectEndpoint, actor, key, output)
}

var errListenerOutput = errors.New("Cursor listener output failed")

// Listen must be started by the current Cursor model as one native Shell
// background task with notify_on_output matching "ZALKI_WAKE ". Only Cursor
// can register that native task; starting this from a hook would not wake a model.
// It blocks on socket accept and consumes no model turns while there is no mail.
// The caller supplies lease acquisition and endpoint inspection; neither callback
// changes the listener's lease lifecycle or owns its socket.
// Acquisition must return a usable handle on success; on error the listener
// ignores the handle. A failed acquisition owns no listener resources.
func Listen(ctx context.Context, acquire func(actor, key string) (agent.ListenerHandle, error), inspect func(string) (*model.Endpoint, error), actor, key string, output io.Writer) (resultErr error) {
	lease, err := acquire(actor, key)
	if err != nil {
		return err
	}
	defer func() { lease.Close(resultErr) }()
	listener, cleanup, err := wakelisten.Open("zalki-cursor-")
	if err != nil {
		return err
	}
	defer cleanup()
	defer listener.Close() //nolint:errcheck // Cancellation may already have closed the listener.
	endpoint, err := inspect(listener.Addr().String())
	if err != nil {
		return err
	}
	if err := lease.Arm(endpoint); err != nil {
		return err
	}
	stopClose := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stopClose()
	if _, err := fmt.Fprintln(output, "ZALKI_LISTENER_READY", actor); err != nil {
		return err
	}
	// A process that cannot write to its native task output never completed
	// setup. Keep the recovery guard in that case instead of retrying forever.
	if err := lease.Confirm(listenerConfirmed); err != nil {
		return err
	}
	// Invalid or stale hints cannot terminate the valid listener, and neither
	// their content nor their errors are printed into the model's inbox.
	return wakelisten.Serve(ctx, listener, lease, "Cursor", printWake(output), func(err error) bool { return errors.Is(err, errListenerOutput) }, lease.RejectHint)
}

// listenerConfirmed resets the recovery guard once a listener is announced.
func listenerConfirmed(v model.SessionView) (json.RawMessage, error) {
	state := decodeCursorState(v.AdapterState)
	state.RecoveryAttempted = false
	return encodeCursorState(state), nil
}

// printWake is the Cursor wake action: one ZALKI_WAKE line for a validated,
// unread message. Only validated IDs enter notifications; peer text stays in the
// journal. A failed write ends the listener (errListenerOutput).
func printWake(output io.Writer) func(messageID string) error {
	return func(id string) error {
		if _, err := fmt.Fprintln(output, "ZALKI_WAKE", id); err != nil {
			return fmt.Errorf("%w: %w", errListenerOutput, err)
		}
		return nil
	}
}

// consumeHint handles one hint on conn.
func consumeHint(conn net.Conn, lease deliveryLease, output io.Writer) error {
	return wakelisten.Consume(conn, lease, "Cursor", printWake(output))
}
