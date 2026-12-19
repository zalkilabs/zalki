package plugins

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func TestOwnerCommandWorksWithoutTakingTheServingLease(t *testing.T) {
	store, _ := hostStore(t)
	feed := pluginfeed.NewPluginFeed(store, "fake-notifier")
	cancel, done := startHost(t, store)
	var before pluginfeed.PluginFeedStatus
	eventually(t, func() bool { var err error; before, err = feed.PluginStatus(); return err == nil && !before.GapPending })
	lease, err := feed.AcquirePluginLease()
	if err == nil {
		_ = lease.Close()
		t.Fatal("positive serving control has no live lease")
	}
	var out bytes.Buffer
	if err := RunOwnerCommand(t.Context(), store, "fake-notifier", []string{"owner-command"}, strings.NewReader(""), &out, &out, nil); err != nil || out.String() != "owner complete\n" {
		t.Fatal(out.String(), err)
	}
	second, err := feed.AcquirePluginLease()
	if err == nil {
		_ = second.Close()
		t.Fatal("foreground released the serving lease")
	}
	after, err := feed.PluginStatus()
	if err != nil || before.ID != after.ID || before.Revision != after.Revision || before.Epoch != after.Epoch {
		t.Fatal("unrelated serving binding changed", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestOwnerLaunchRefusesChangedIdentityAfterStart(t *testing.T) {
	for name, change := range map[string]func(*testing.T, string){"replacement": replaceSameSize, "rewrite": rewriteInPlace, "mode": changeMode} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "plugin")
			writeExecutable(t, file, pinFirst)
			pinned := identityOf(t, file)
			change(t, file)
			err := runOwnerLaunch(t.Context(), file, nil, t.TempDir(), pinned, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, nil)
			if !errors.Is(err, errPinChangedAtStart) {
				t.Fatal("post-start identity drift accepted", err)
			}
			if runningFile(t, file) {
				t.Fatal("changed child not reaped")
			}
		})
	}
}

func TestOwnerCommandCancellationAndMissingInstallation(t *testing.T) {
	store, _ := hostStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := RunOwnerCommand(ctx, store, "fake-notifier", nil, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatal("canceled owner command started", err)
	}
	err = RunOwnerCommand(t.Context(), store, "missing", nil, nil, &bytes.Buffer{}, &bytes.Buffer{}, nil)
	if err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), "plugins", "missing.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing owner command took a lease", err)
	}
}

func ownerCommandTestMain() {
	if len(os.Args) == 3 && os.Args[1] == "host-fake-child" && os.Args[2] == "owner-command" {
		fmt.Println("owner complete")
		os.Exit(0)
	}
}
