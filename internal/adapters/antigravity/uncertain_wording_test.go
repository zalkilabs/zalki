package antigravity

import "testing"

// Core shows these sentences for an unconfirmed delivery to this client; the
// wording is the adapter's, not core's. Each has one %s for the message id.
func TestDescriptorDeclaresTheUncertainDeliveryWording(t *testing.T) {
	d := New(true).Descriptor()
	const label = "Antigravity"
	if want := "Message %s may already be in your " + label + " chat. If you can see it, ACK it; otherwise tell the sender delivery is still unconfirmed. Sending another copy may duplicate it."; d.UncertainReceiver != want {
		t.Fatalf("UncertainReceiver = %q", d.UncertainReceiver)
	}
	if want := "The receiver ACKed message %s, but " + label + " did not confirm the earlier delivery attempt."; d.UncertainAcknowledged != want {
		t.Fatalf("UncertainAcknowledged = %q", d.UncertainAcknowledged)
	}
}
