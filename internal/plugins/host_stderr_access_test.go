package plugins

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

const accessStderrSentinel = "access-private-stderr-sentinel"

// No capability is required by this hello: extended-only grants must reach the
// ordinary child failure, not a host-made missing-feed hint that hides stderr.
func failAfterAccessStderr(state string) error {
	if err := recordHostFrames(state); err != nil {
		return err
	}
	if _, err := os.Stderr.WriteString(accessStderrSentinel); err != nil {
		return err
	}
	return errors.New("fixture stopped after stderr")
}

func TestHostStderrUsesMessageAccess(t *testing.T) {
	for _, test := range []struct {
		name   string
		access pluginfeed.PluginAccess
		hide   bool
	}{
		{"receive", pluginfeed.PluginAccess{Receive: true}, true},
		{"send-only", pluginfeed.PluginAccess{Send: []string{"session"}}, true},
		{"read-only", pluginfeed.PluginAccess{Read: []string{"session"}}, true},
		{"status-only", pluginfeed.PluginAccess{Status: true}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkHostStderrAccess(t, test.access, test.hide)
		})
	}
}

func stderrAccessStore(t *testing.T, access pluginfeed.PluginAccess) (bus.Store, model.Session) {
	t.Helper()
	store, session := hostStore(t)
	if len(access.Send) > 0 {
		access.Send = []string{session.ID}
	}
	if len(access.Read) > 0 {
		access.Read = []string{session.ID}
	}
	feed := pluginfeed.NewPluginFeed(store, "fake-notifier")
	if err := feed.EnablePluginFeed(false); err != nil {
		t.Fatal(err)
	}
	if err := feed.GrantPluginAccess(access); err != nil {
		t.Fatal(err)
	}
	if err := feed.EnablePluginFeed(true); err != nil {
		t.Fatal(err)
	}
	return store, session
}

func checkHostStderrAccess(t *testing.T, access pluginfeed.PluginAccess, hide bool) {
	t.Helper()
	store, _ := stderrAccessStore(t, access)
	if err := os.WriteFile(filepath.Join(hostData(store), ".child-mode"), []byte("access-stderr"), 0600); err != nil {
		t.Fatal(err)
	}
	err := Run(t.Context(), store, "fake-notifier", io.Discard, nil)
	if frames := readHostFrames(t, store); !strings.Contains(frames, `"hello_ok"`) {
		t.Fatalf("STDERR_ACCESS_DID_NOT_COMPLETE_HELLO: %q", frames)
	}
	if err == nil {
		t.Fatal("STDERR_ACCESS_CHILD_DID_NOT_FAIL")
	}
	if hide {
		if err.Error() != "plugin request host failed" {
			t.Fatalf("MESSAGE_ACCESS_STDERR_VISIBLE: %v", err)
		}
	} else if !strings.Contains(err.Error(), accessStderrSentinel) {
		t.Fatalf("STATUS_ONLY_STDERR_WITHHELD: %v", err)
	}
}

func closeFeedBeforeAck() error {
	reader := bufio.NewReaderSize(os.Stdin, maxFrame+1)
	for skipHostFrame(reader) {
	}
	offer, err := readFrame(reader)
	if err != nil {
		return err
	}
	if _, err := os.Stderr.WriteString(accessStderrSentinel); err != nil {
		return err
	}
	if err := os.Stdin.Close(); err != nil {
		return err
	}
	// After ACK, the host's next feed offer must hit the closed pipe while
	// the child's stdout is open.
	if err := writeFrame(os.Stdout, frame{Ack: offer.ID}); err != nil {
		return err
	}
	time.Sleep(10 * time.Second)
	return nil
}

func TestMessageAccessHostReturnsSafeFeedWriteError(t *testing.T) {
	store, session := stderrAccessStore(t, pluginfeed.PluginAccess{Status: true, Receive: true})
	if err := os.WriteFile(filepath.Join(hostData(store), ".child-mode"), []byte("feed-write-stderr"), 0600); err != nil {
		t.Fatal(err)
	}
	_, done := startHost(t, store)
	waitHostFeedCut(t, store, "fake-notifier", "enabled")
	if err := store.Update(session.ID, model.StateBusy, false); err != nil {
		t.Fatal(err)
	}
	waitHostFeedFloor(t, store, "fake-notifier", session.ID)
	if err := store.Update(session.ID, model.StateReady, false); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, syscall.EPIPE) || err.Error() != "plugin feed write part 1 (0 bytes written)" {
			t.Fatalf("unexpected host result: %v", err)
		}
	case <-time.After(childWait):
		t.Fatal("host did not stop after the feed pipe closed")
	}
}
