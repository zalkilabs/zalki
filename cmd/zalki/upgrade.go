package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/install"
)

const (
	caskName        = "zalkilabs/tap/zalki"
	upgradeSuccess  = "Upgrade successful"
	configOnlyDone  = "Configuration refreshed"
	brewUpgradeHint = "brew upgrade --cask " + caskName
	// brewPipeWaitDelay bounds inherited output-pipe waits after brew exits
	// or its context is cancelled.
	brewPipeWaitDelay = 2 * time.Second
)

// binaryLocation describes how the running binary was installed. Resolved is the
// real executable; Binary is the stable path clients are configured with.
type binaryLocation struct {
	Binary, Resolved string
}

// Tests replace these to run against disposable fixtures.
var (
	locateInstallation = func() (binaryLocation, error) {
		binary, err := installationBinary()
		if err != nil {
			return binaryLocation{}, err
		}
		executable, err := os.Executable()
		if err != nil {
			return binaryLocation{}, err
		}
		resolved, err := filepath.EvalSymlinks(executable)
		return binaryLocation{Binary: binary, Resolved: resolved}, err
	}
	lookPath = exec.LookPath
)

// caskPrefix returns the Homebrew prefix when path lies in the zalki cask's
// Caskroom directory.
func caskPrefix(path string) (string, bool) {
	parts := strings.Split(filepath.Clean(path), string(filepath.Separator))
	for i := 2; i+2 < len(parts); i++ {
		if parts[i] == "Caskroom" && parts[i+1] == "zalki" {
			return string(filepath.Separator) + filepath.Join(parts[:i]...), true
		}
	}
	return "", false
}

// findBrew prefers the brew of the prefix zalki itself was installed from, so
// another brew earlier on PATH does not run the upgrade.
func findBrew(prefix string) (string, error) {
	own := filepath.Join(prefix, "bin", "brew")
	if info, err := os.Stat(own); err == nil && !info.IsDir() {
		return own, nil
	}
	if path, err := lookPath("brew"); err == nil {
		return path, nil
	}
	return "", errors.New("zalki was installed with Homebrew but brew was not found; run `" + brewUpgradeHint + "` and then `zalki upgrade --config-only`")
}

type upgradePreview struct {
	install.Report
	BinaryUpgrade string `json:"binary_upgrade"`
}

type upgradeFlags struct {
	dryRun, configOnly, finish bool
}

func newUpgradeCommand(opts *commandOptions) *cobra.Command {
	var f upgradeFlags
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade zalki and refresh client integration configuration",
		Long: "Upgrade the Homebrew-installed zalki binary, then refresh managed client configuration " +
			"with the new build. Settings are backed up before changes.\n\n" +
			"Use --dry-run to preview the configuration changes without upgrading or editing anything. " +
			"For installs not managed by Homebrew, install the new binary yourself and run " +
			"`zalki upgrade --config-only`.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runUpgrade(cmd, opts, f) },
	}
	cmd.Flags().BoolVar(&f.dryRun, "dry-run", false, "preview configuration changes without upgrading the binary or editing settings")
	cmd.Flags().BoolVar(&f.configOnly, "config-only", false, "refresh configuration for the installed binary without upgrading it")
	cmd.Flags().BoolVar(&f.finish, "finish-upgrade", false, "internal: refresh configuration after the binary upgrade")
	_ = cmd.Flags().MarkHidden("finish-upgrade")
	return cmd
}

func runUpgrade(cmd *cobra.Command, opts *commandOptions, f upgradeFlags) error {
	configOnly := f.configOnly || f.finish
	where, err := locateInstallation()
	if err != nil {
		return err
	}
	prefix, cask := caskPrefix(where.Resolved)
	if f.dryRun {
		return previewUpgrade(cmd, opts, where.Binary, cask, configOnly)
	}
	if !configOnly {
		return upgradeInstalledBinary(cmd, opts, where, prefix, cask)
	}
	report, err := refreshConfiguration(cmd, opts, where.Binary)
	if err != nil {
		return err
	}
	message := configOnlyDone
	if f.finish {
		message = upgradeSuccess
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), message); err != nil {
		return err
	}
	if err := upgradeNotices(cmd, opts, report); err != nil {
		return err
	}
	if err := skipSummary(cmd, opts, report); err != nil {
		return err
	}
	return endUpgrade(cmd, opts, report, f.finish)
}

// endUpgrade starts Zalki's own background job again after a binary upgrade,
// then asks about a client's background server. The question comes last, so
// an interrupted question leaves no step of the upgrade undone.
func endUpgrade(cmd *cobra.Command, opts *commandOptions, report install.Report, finish bool) error {
	// A failed restart is the error to show: it must not be joined with the
	// skipped-client error, which prints nothing.
	if finish {
		if err := kickstartAfterUpgrade(cmd, opts); err != nil {
			return err
		}
	}
	if err := offerServerRestart(cmd, opts); err != nil {
		return err
	}
	if !finish {
		return skippedClientsError(report)
	}
	if len(report.Skipped) > 0 {
		return errSkippedAfterUpgrade
	}
	return nil
}

// kickstartAfterUpgrade starts the owned background job again (never
// killing it) so it runs the new build; stdout stays the same.
func kickstartAfterUpgrade(cmd *cobra.Command, opts *commandOptions) error {
	service, err := opts.service()
	if err != nil {
		return err
	}
	target := newLoginItemTarget(opts, service.Store.Dir())
	if target == nil {
		return nil
	}
	if _, err := target.kickstart(cmd.Context()); err != nil {
		_, werr := fmt.Fprintf(cmd.ErrOrStderr(), loginItemRootFailed+"\n", trimSentence(err))
		return werr
	}
	return nil
}

func upgradeInstalledBinary(cmd *cobra.Command, opts *commandOptions, where binaryLocation, prefix string, cask bool) error {
	if !cask {
		return errors.New("zalki was not installed with Homebrew, so it cannot upgrade its own binary; " +
			"install the new version the way you installed this one, then run `zalki upgrade --config-only`")
	}
	brew, err := findBrew(prefix)
	if err != nil {
		return err
	}
	// Validate ownership and client conflicts before changing the binary.
	// The new binary replans under the installer lock before applying.
	if _, err := manageConfiguration(opts, where.Binary, false); err != nil {
		return err
	}
	if err := runBrewUpgrade(cmd.Context(), brew); err != nil {
		return err
	}
	return finishWithNewBinary(cmd, opts, where.Binary)
}

func previewUpgrade(cmd *cobra.Command, opts *commandOptions, binary string, cask, configOnly bool) error {
	report, err := manageConfiguration(opts, binary, false)
	if err != nil {
		return err
	}
	step := "unavailable: not a Homebrew install; install the new binary yourself, then run zalki upgrade --config-only"
	switch {
	case configOnly:
		step = "skipped (--config-only)"
	case cask:
		step = brewUpgradeHint
	}
	return errors.Join(encodeOutput(cmd, upgradePreview{Report: report, BinaryUpgrade: step}), skippedClientsError(report))
}

func manageConfiguration(opts *commandOptions, binary string, apply bool) (install.Report, error) {
	service, err := opts.service()
	if err != nil {
		return install.Report{}, err
	}
	return install.Manage(installDeclarations(opts.registry, opts.snapshot.Paths.ConfigFile.Value), install.Request{
		Action: "upgrade", Binary: binary, StateDir: service.Store.Dir(), HomeDir: opts.home, ConfigFile: opts.snapshot.Paths.ConfigFile.Value, Apply: apply,
	})
}

// refreshConfiguration writes the configuration and prints the notes of the
// run, except the lines about skipped clients: skipSummary sums those up once.
func refreshConfiguration(cmd *cobra.Command, opts *commandOptions, binary string) (install.Report, error) {
	report, err := manageConfiguration(opts, binary, true)
	if err != nil {
		return report, err
	}
	var skippedLines []string
	for _, skipped := range report.Skipped {
		skippedLines = append(skippedLines, skipped.Notes...)
	}
	for _, note := range report.Notes {
		if slices.Contains(skippedLines, note) {
			continue
		}
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), note); err != nil {
			return report, err
		}
	}
	opts.logger.InfoContext(cmd.Context(), "upgrade.configuration_refreshed")
	return report, nil
}

// upgradeNotices prints the install notice of each client whose settings this
// upgrade changed: for Codex, the step that trusts the changed hooks again.
// A client whose files were not touched gets no notice.
func upgradeNotices(cmd *cobra.Command, opts *commandOptions, report install.Report) error {
	return printInstallNotices(opts.registry, changedKinds(opts, report), func(line string) error {
		_, err := fmt.Fprintln(cmd.ErrOrStderr(), line)
		return err
	})
}

// changedKinds lists the configured clients whose settings files this run
// changed. A client whose files were not touched is not in the list.
func changedKinds(opts *commandOptions, report install.Report) []string {
	changed := map[string]bool{}
	for _, path := range report.Paths {
		if name, ok := report.Clients[path]; ok {
			changed[name] = true
		}
	}
	var kinds []string
	for _, kind := range report.Configured {
		if changed[kindLabel(opts, kind)] {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// skipSummary says in two lines which clients were configured, which were
// skipped and why, and what to do next. It prints nothing when no client was skipped.
func skipSummary(cmd *cobra.Command, opts *commandOptions, report install.Report) error {
	if len(report.Skipped) == 0 {
		return nil
	}
	var configured []string
	for _, kind := range report.Configured {
		configured = append(configured, kindLabel(opts, kind))
	}
	skipped := make([]string, 0, len(report.Skipped))
	for _, client := range report.Skipped {
		skipped = append(skipped, client.Name+" ("+strings.TrimSuffix(plainText(client.Reason), ".")+")")
	}
	line := ""
	if len(configured) > 0 {
		line = "Configured: " + strings.Join(configured, ", ") + ". "
	}
	line += "Skipped: " + strings.Join(skipped, ", ") + "."
	next := report.Skipped[0].Notes[len(report.Skipped[0].Notes)-1]
	_, err := fmt.Fprintln(cmd.ErrOrStderr(), line+"\n"+next)
	return err
}

// Brew output is hidden on success; on failure its tail explains why. A
// cancelled context stops brew and fails the upgrade before any handoff.
func runBrewUpgrade(ctx context.Context, brew string) error {
	var out bytes.Buffer
	c := exec.CommandContext(ctx, brew, "upgrade", "--cask", caskName)
	c.Stdout, c.Stderr = &out, &out
	c.WaitDelay = brewPipeWaitDelay
	if err := c.Run(); err != nil {
		detail := strings.TrimSpace(out.String())
		if len(detail) > 2000 {
			detail = "..." + detail[len(detail)-2000:]
		}
		return fmt.Errorf("`%s` failed: %w; configuration was not changed\n%s", brewUpgradeHint, err, detail)
	}
	return nil
}

// The running process is the old build and its package directory may be gone,
// so the new build must write the configuration.
func finishWithNewBinary(cmd *cobra.Command, opts *commandOptions, binary string) error {
	args := []string{"upgrade", "--finish-upgrade", "--config", opts.snapshot.Paths.ConfigFile.Value, "--state", opts.snapshot.Paths.StateDir.Value}
	for _, name := range []string{"log-level", "log-file"} {
		if flag := cmd.Flags().Lookup(name); flag != nil && flag.Changed {
			args = append(args, "--"+name+"="+flag.Value.String())
		}
	}
	c := exec.CommandContext(cmd.Context(), binary, args...) //nolint:gosec // G204: installationBinary checked this absolute installed path against os.Executable before the upgrade.
	c.Stdin, c.Stdout, c.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
	if err := c.Run(); err != nil {
		return finishError(err)
	}
	return nil
}

// finishError explains a failed finish step. Exit status exitSkippedClients means
// the new build configured what it could and has said which client it skipped;
// the old build adds nothing, so the user sees one account of it.
func finishError(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == exitSkippedClients {
		return fmt.Errorf("a client was skipped: %w", errReported)
	}
	return fmt.Errorf("the binary was upgraded but refreshing configuration failed (%w); run `zalki upgrade --config-only` to retry", err)
}

// exitSkippedClients is the exit status of the new build when it upgraded and
// configured what it could and skipped a client. It is for the old build that
// started it; the user sees exit status 1.
const exitSkippedClients = 4

// errSkippedAfterUpgrade is returned by the internal finish step. Its output is
// complete, so nothing more is printed.
var errSkippedAfterUpgrade = fmt.Errorf("a client was skipped: %w", errReported)
