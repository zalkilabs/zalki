package plugins

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

// RunOwnerCommand runs the installed artifact in the foreground with the caller's
// environment and streams. The CLI applies its identified-chat convention first;
// this function is not an owner attestation or a sandbox. It takes no serve lease.
// A nil interrupt forwards INT on cancellation; the CLI may preserve the original
// signal instead. Cancellation allows five seconds before forced cleanup.
func RunOwnerCommand(ctx context.Context, store bus.Store, name string, args []string, input io.Reader, output, diagnostic io.Writer, interrupt func(*os.Process) error) error {
	feed := pluginfeed.NewPluginFeed(store, name)
	status, err := feed.PluginStatus()
	if err != nil {
		return err
	}
	if status.ID == "" {
		return fmt.Errorf("plugin %q is not installed", name)
	}
	launch, pinned, _, err := prepareLaunch(status)
	if err != nil {
		return fmt.Errorf("plugin executable could not be verified; install it again: %w", err)
	}
	current, err := feed.PluginStatus()
	if err != nil {
		return err
	}
	if current.ID != status.ID || current.Launch == nil || current.Launch.PinSHA256 != launch.PinSHA256 || current.Launch.Executable != launch.Executable || current.Launch.SHA256 != launch.SHA256 || !slices.Equal(current.Launch.Args, launch.Args) {
		return errors.New("plugin installation changed before launch; install it again")
	}
	argv := append(append([]string{}, launch.Args...), args...)
	return runOwnerLaunch(ctx, launch.Executable, argv, status.DataDir, pinned, input, output, diagnostic, interrupt)
}

func runOwnerLaunch(ctx context.Context, binary string, args []string, cwd string, pinned fileIdentity, input io.Reader, output, diagnostic io.Writer, interrupt func(*os.Process) error) error {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = cwd
	cmd.Stdin, cmd.Stdout, cmd.Stderr = input, output, diagnostic
	// Every cancellation gives the foreground program time to handle its signal.
	// This also covers TERM/HUP sent only to the wrapper, not its process group.
	cmd.Cancel = func() error {
		var err error
		if interrupt == nil {
			err = cmd.Process.Signal(os.Interrupt)
		} else {
			err = interrupt(cmd.Process)
		}
		if err != nil {
			return err
		}
		// Keep the child's completed status and genuine Wait I/O failures, rather
		// than having exec replace a handled zero exit with ctx.Err().
		return os.ErrProcessDone
	}
	cmd.WaitDelay = 5 * time.Second
	var err error
	cmd.ExtraFiles, err = isolatedChildFiles(nil)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if !stillPinned(binary, pinned) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return errPinChangedAtStart
	}
	return cmd.Wait()
}
