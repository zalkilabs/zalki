package plugins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/platform"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func TestPlainFeedPipeBackpressureReleasesStoreAndCancels(t *testing.T) {
	store, session := hostStore(t)
	feed := pluginfeed.NewPluginFeed(store, "fake-notifier")
	owner, err := feed.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	c, cancel, _, _, _ := gracefulChildFixture(t, "no-read")
	if err := c.input.SetWriteDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.input.Write(make([]byte, 1<<20)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("fixture has no actual backpressure", err)
	}
	host := &v2Host{service: &bus.Service{Store: store}, ctx: c.parent, feed: feed, binding: captureFeedFeatures(&owner, []string{capFeed}), child: c, enabled: []string{capFeed}, acks: make(chan string, 1)}
	done := make(chan error, 1)
	go func() { done <- host.tick() }()
	eventually(t, func() bool {
		return pluginGoroutineContains("plugins.(*v2Host).writeFeedPart", "internal/poll.(*FD).Write")
	})
	fd, err := platform.OpenLockFile(filepath.Join(store.Dir(), "lock"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer platform.CloseLockFile(fd)
	if err := platform.LockExclusive(fd, true); err != nil {
		t.Fatal("F_HOST_BLOCKED_PIPE_NEVER_HOLDS_STORE_LOCK", err)
	}
	if err := platform.Unlock(fd); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(session.ID, model.StateBusy, false); err != nil {
		t.Fatal("F_HOST_NATIVE_OPERATION_PROGRESS_DURING_BLOCKED_FEED", err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, errChildCanceled) {
			t.Fatal("F_HOST_BATCH_CANCEL_RETAINS_PIPE_CAUSE", err)
		}
	case <-time.After(childWait):
		t.Fatal("F_HOST_BATCH_CANCEL_UNBLOCKS_ACTUAL_PIPE")
	}
	if host.offer != nil || !host.offerAt.IsZero() {
		t.Fatal("F_HOST_ACK_TIMEOUT_STARTS_ONLY_AFTER_COMPLETE_END")
	}
}

func TestFeedPipeBackpressureExpiresWithSafeDiagnostics(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if err := writer.SetWriteDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(make([]byte, 1<<20)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("fixture has no actual backpressure", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	host := &v2Host{child: &child{input: writer, parent: ctx}}
	// Closing on cancellation keeps a missing deadline from hanging the test.
	stop := context.AfterFunc(ctx, func() { _ = writer.Close() })
	defer stop()
	const payload = "private feed data"
	_, err = host.writeFeedPart([]byte(payload), 2, 100*time.Millisecond)
	if !errors.Is(err, os.ErrDeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("expected bounded pipe timeout, got %v", err)
	}
	if !strings.Contains(err.Error(), "plugin feed write part 2 (0 bytes written)") || strings.Contains(err.Error(), payload) {
		t.Fatalf("unexpected write diagnostics: %v", err)
	}
}
