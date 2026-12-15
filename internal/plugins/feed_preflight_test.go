package plugins

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func TestFeedStartupReachesReadinessAfterSlowPreflight(t *testing.T) {
	store, _ := hostStore(t)
	feed := pluginfeed.NewPluginFeed(store, "fake-notifier")
	owner, err := feed.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	host := &v2Host{
		ctx: ctx, feed: feed, binding: captureFeedFeatures(&owner, []string{capFeed}),
		child: &child{input: writer, parent: ctx}, enabled: []string{capFeed},
		nextFeedPart: func(ctx context.Context, binding *pluginfeed.PluginFeedStatus, id string, part int) (pluginfeed.PluginDelivery, error) {
			time.Sleep(1100 * time.Millisecond)
			return feed.NextPluginFeed(ctx, binding, id, part)
		},
	}
	ready, output := io.Pipe()
	defer ready.Close()
	done := make(chan error, 1)
	go func() {
		err := host.loop(output, "fake-notifier ready")
		_ = output.CloseWithError(err)
		done <- err
	}()
	line, err := bufio.NewReader(ready).ReadString('\n')
	cancel()
	if err != nil || line != "fake-notifier ready\n" {
		t.Fatalf("host did not report readiness after slow feed preflight: %q, %v", line, err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := input.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var frame struct{ ID string }
	if err := json.NewDecoder(input).Decode(&frame); err != nil || frame.ID == "" {
		t.Fatalf("ready without a feed offer: %v", err)
	}
}
