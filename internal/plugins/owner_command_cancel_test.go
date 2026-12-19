package plugins

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func TestOwnerCommandExplicitCancellationPreservesHandledStatus(t *testing.T) {
	for _, code := range []int{0, 27} {
		t.Run(strconv.Itoa(code), func(t *testing.T) { checkOwnerCancellation(t, code, false) })
	}
}

func TestOwnerCommandExplicitCancellationBoundsAnIgnoringChild(t *testing.T) {
	checkOwnerCancellation(t, 0, true)
}

func checkOwnerCancellation(t *testing.T, code int, ignore bool) {
	t.Helper()
	store, _ := hostStore(t)
	script := fmt.Sprintf("#!/bin/sh\ntrap 'printf cleanup > cleanup; exit %d' INT\nprintf ready > ready\nwhile :; do IFS= read -r line || :; done\n", code)
	if ignore {
		script = "#!/bin/sh\ntrap '' INT\nprintf ready > ready\nwhile :; do IFS= read -r line || :; done\n"
	}
	file := filepath.Join(t.TempDir(), "plugin")
	writeExecutable(t, file, []byte(script))
	feed := pluginfeed.NewPluginFeed(store, "interruptible")
	if err := feed.AddExternalPlugin(file, nil); err != nil {
		t.Fatal(err)
	}
	status, err := feed.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RunOwnerCommand(ctx, store, "interruptible", nil, input, &bytes.Buffer{}, &bytes.Buffer{}, nil)
	}()
	eventually(t, func() bool {
		b, err := os.ReadFile(filepath.Join(status.DataDir, "ready"))
		return err == nil && string(b) == "ready"
	})
	cancel()
	select {
	case err := <-done:
		checkOwnerCancellationResult(t, err, code, ignore)
	case <-time.After(10 * time.Second):
		t.Fatal("explicit cancellation exceeded cleanup bound")
	}
	if !ignore {
		b, err := os.ReadFile(filepath.Join(status.DataDir, "cleanup"))
		if err != nil || string(b) != "cleanup" {
			t.Fatal("cleanup missing", err)
		}
	}
}

type ownerCancelFailureWriter struct {
	cancel context.CancelFunc
	err    error
}

func (w ownerCancelFailureWriter) Write([]byte) (int, error) { w.cancel(); return 0, w.err }

func TestOwnerCommandKeepsIOErrorWhenCancellationIsHandled(t *testing.T) {
	store, _ := hostStore(t)
	file := filepath.Join(t.TempDir(), "plugin")
	writeExecutable(t, file, []byte("#!/bin/sh\ntrap 'printf cleanup > cleanup; exit 0' INT\nprintf ready\nwhile :; do IFS= read -r line || :; done\n"))
	feed := pluginfeed.NewPluginFeed(store, "interruptible")
	if err := feed.AddExternalPlugin(file, nil); err != nil {
		t.Fatal(err)
	}
	status, err := feed.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	input, keepOpen, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer keepOpen.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sentinel := errors.New("fixture output failed")
	err = RunOwnerCommand(ctx, store, "interruptible", nil, input, ownerCancelFailureWriter{cancel, sentinel}, &bytes.Buffer{}, nil)
	if !errors.Is(err, sentinel) {
		t.Fatal("genuine Wait IO failure was hidden", err)
	}
	cleanup, err := os.ReadFile(filepath.Join(status.DataDir, "cleanup"))
	if err != nil || string(cleanup) != "cleanup" {
		t.Fatal("success-status cleanup did not run", err)
	}
}

func checkOwnerCancellationResult(t *testing.T, err error, code int, ignore bool) {
	t.Helper()
	var exit *exec.ExitError
	switch {
	case ignore:
		if !errors.As(err, &exit) || exit.ExitCode() != -1 {
			t.Fatal("ignoring child was not killed", err)
		}
	case code == 0:
		if err != nil {
			t.Fatal("handled zero status was replaced", err)
		}
	default:
		if !errors.As(err, &exit) || exit.ExitCode() != code {
			t.Fatal("handled status changed", err)
		}
	}
}
