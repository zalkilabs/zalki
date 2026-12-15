package plugins

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

// RunOptions configures the plugin host. Its zero value runs in the
// foreground with the default feed-write allowance.
type RunOptions struct {
	Control          *os.File
	FeedWriteTimeout time.Duration
}

// Run owns one plugin child; only the bounded feed API enters Store flock.
// With a control pipe, Run reports ready and stopped frames on it instead of
// printing, and the plugin joins the supervisor's process group.
func Run(ctx context.Context, store bus.Store, name string, output io.Writer, options *RunOptions) (resultErr error) {
	if ctx.Err() != nil {
		return nil
	}
	if options == nil {
		options = &RunOptions{}
	}
	var sup *supervision
	if options.Control != nil {
		sup = &supervision{file: options.Control}
		var stop func()
		output, stop = sup.readyPipe()
		defer func() {
			stop() // the ready frame, if any, is written before the stopped one
			_ = sup.send("stopped", sup.stopCode(resultErr))
		}()
	}
	if !filepath.IsAbs(store.Dir()) {
		return errors.New("plugin requires an absolute state directory")
	}
	feed := pluginfeed.NewPluginFeed(store, name)
	status, err := feed.PluginStatus()
	if err != nil {
		return err
	}
	if !status.Enabled {
		return fmt.Errorf("%s is disabled", name)
	}
	lease, err := feed.AcquirePluginLease()
	if err != nil {
		return err
	}
	defer lease.Close() //nolint:errcheck // Close only after the child is reaped; never explicitly unlock.
	if err := feed.SettleInboxIndex(); err != nil {
		return err
	}
	status, err = checkInstallation(feed, status.ID)
	if err != nil {
		return err
	}
	sup.bind(&status)
	launch, pinned, ready, err := sup.prepare(status)
	if err != nil {
		return err
	}
	c, err := launchChild(ctx, launch.Executable, pinned, launch.Args, status.DataDir, "", lease, sup == nil)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}
		return err
	}
	// A plugin with message grants may see message text, so its stderr is
	// never shown, from the start: also when its hello fails or times out.
	// A feed-only plugin sees no text; its stderr is shown.
	sup.started(c.cmd.Process.Pid)
	c.readMode.Store(status.Access.Messages())
	requested := false
	defer func() { resultErr = c.finish(ctx, resultErr, requested) }()
	enabled, err := greet(c, grantedCapabilities(&status))
	if err != nil {
		return helloError(name, err)
	}
	service := &bus.Service{Store: store, PluginInbox: pluginfeed.AdmitPluginInbox, PluginSend: pluginfeed.BoundPluginSend(&status)}
	requested, err = runV2Host(ctx, feed, service, &status, c, output, ready, enabled, options.FeedWriteTimeout)
	return err
}

func checkInstallation(feed pluginfeed.PluginFeed, id string) (pluginfeed.PluginFeedStatus, error) {
	current, err := feed.PluginStatus()
	if err != nil {
		return current, err
	}
	if !current.Enabled || current.ID != id {
		return current, errors.New("plugin installation changed before launch")
	}
	return current, nil
}

// prepareLaunch captures the executable's identity BEFORE the digest check,
// so a file swapped after the check is caught when it has started.
func prepareLaunch(status pluginfeed.PluginFeedStatus) (pluginfeed.PluginLaunch, fileIdentity, string, error) {
	ready := status.Name + " ready"
	if status.Launch == nil {
		return pluginfeed.PluginLaunch{}, fileIdentity{}, "", errors.New("plugin has no external executable")
	}
	pinned, err := pinnedIdentity(status.Launch.Executable)
	if err == nil {
		err = status.Launch.Verify()
	}
	if err != nil {
		return pluginfeed.PluginLaunch{}, fileIdentity{}, "", err
	}
	return *status.Launch, pinned, ready, nil
}
