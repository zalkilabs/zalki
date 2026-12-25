package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/config"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/platform"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// The Antigravity wake helper. A chat starts it with one fixed command,
// "agy-listen --start", which checks where it runs, starts the helper in a
// session of its own, waits until the helper listens, prints one fixed line and
// ends. The helper ("--serve", started only by --start) keeps running until the
// chat's client process quits.
const (
	agyKind       = "antigravity"
	agyReadyLine  = "ZALKI_AGY_WAKE_READY"
	agyFailedLine = "ZALKI_AGY_WAKE_FAILED"

	envConversation = "ANTIGRAVITY_CONVERSATION_ID"
	envAddress      = "ANTIGRAVITY_LS_ADDRESS"
	envCSRF         = "ANTIGRAVITY_CSRF_TOKEN"
	envAgentAPIExe  = "ANTIGRAVITY_AGENTAPI_EXE"
)

// The fixed reasons of a failed start. Nothing else is ever printed: the raw
// errors can hold paths and the language server's address.
const (
	agyReasonArgv      = "the helper must run exactly as the command it was given"
	agyReasonOff       = "idle wake is off"
	agyReasonNoChat    = "this shell has no Antigravity connection"
	agyReasonNoOwner   = "no Antigravity process above this command"
	agyReasonExe       = "the agentapi program is not the Antigravity command of this chat"
	agyReasonNoOffer   = "the chat has no offer to start the helper"
	agyReasonHasHelper = "this chat already has a helper"
	agyReasonCannot    = "the helper could not start"
	agyReasonTooLate   = "the helper did not start in time; to wait longer, run: zalki config set antigravity.helper_start_wait 60s"
)

// agyKnownReasons are the texts a helper may report to --start.
var agyKnownReasons = []string{
	agyReasonArgv, agyReasonOff, agyReasonNoChat, agyReasonNoOwner, agyReasonExe, agyReasonNoOffer, agyReasonHasHelper, agyReasonCannot,
	"no Antigravity connection in this shell", "the helper runs inside the terminal sandbox", "Antigravity is no longer running",
	"the wake was not confirmed", "Antigravity has quit", "the helper was replaced",
}

// agyArgs is the command line of this process without the program; tests replace it.
var agyArgs = func() []string { return os.Args[1:] }

func newAgyListenCommand(opts *commandOptions) *cobra.Command {
	var start, serve bool
	cmd := &cobra.Command{
		Use: "agy-listen", Short: "Start the Antigravity wake helper of this chat", Hidden: true, Args: cobra.NoArgs,
		Long: "Used by an Antigravity chat, with exactly the command that Zalki gave it. It starts a helper that wakes the idle chat when a message arrives.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch {
			case start && !serve:
				return runAgyStart(opts, cmd)
			case serve && !start:
				return runAgyServe(opts, cmd)
			}
			return errors.New("agy-listen needs --start")
		},
	}
	cmd.Flags().BoolVar(&start, "start", false, "start the helper")
	cmd.Flags().BoolVar(&serve, "serve", false, "run the helper (used by --start only)")
	if err := cmd.Flags().MarkHidden("serve"); err != nil {
		panic(err)
	}
	return cmd
}

// agyCommand is the command line that this process must have been given: the
// pinned arguments of the install, then the subcommand. Any other form, extra or
// repeated flags included, is refused.
func agyCommand(opts *commandOptions, mode string) []string {
	return []string{"--config", opts.snapshot.Paths.ConfigFile.Value, "--state", opts.snapshot.Paths.StateDir.Value, "agy-listen", mode}
}

// agyEnv is what the chat's tool shell gives the helper.
type agyEnv struct{ conversationID, address, csrf, exe string }

func readAgyEnv(lookup func(string) string) (agyEnv, bool) {
	env := agyEnv{lookup(envConversation), lookup(envAddress), lookup(envCSRF), lookup(envAgentAPIExe)}
	valid := env.conversationID != "" && len(env.conversationID) <= 256 && env.address != "" && env.csrf != "" && env.exe != "" &&
		!strings.ContainsFunc(env.conversationID, func(r rune) bool { return r < ' ' || r == 0x7f })
	return env, valid
}

// checkAgyExe returns the real path of the agentapi program when it is the
// Antigravity command of this chat: an absolute path to a regular file of this
// user that is the file the client process runs. Anything else would let a chat
// make the helper run another program on every wake.
func checkAgyExe(exe string, clientExe func() (string, error)) (string, error) {
	// A relative path never equals the absolute path of the client's file, so it
	// is refused below, whatever folder the helper runs in.
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || !platform.OwnedByUser(info) {
		return "", errors.New("not a regular file of this user")
	}
	want, err := clientExe()
	if err != nil || want != resolved {
		return "", errors.New("not the program of the client process")
	}
	return resolved, nil
}

// agyFixedReason turns the end of a helper into one of the fixed reasons.
func agyFixedReason(err error) string {
	var stop *agent.StopError
	if errors.As(err, &stop) && slices.Contains(agyKnownReasons, stop.Reason) {
		return stop.Reason
	}
	code := model.ErrorCodeOf(err)
	if code == model.CodeConflict {
		return agyReasonHasHelper
	}
	if code == model.CodeUnauthorized {
		return agyReasonNoOffer
	}
	return agyReasonCannot
}

// agyChecked is a start that passed every local check.
type agyChecked struct {
	env   agyEnv
	owner *model.ProcessRef
}

// checkAgyStart runs the checks that --start and the helper share. It returns a
// fixed reason when a check fails.
func checkAgyStart(opts *commandOptions, mode string) (agyChecked, string) {
	var checked agyChecked
	if err := opts.loadConfig(); err != nil {
		return checked, agyReasonCannot
	}
	if !slices.Equal(agyArgs(), agyCommand(opts, mode)) {
		return checked, agyReasonArgv
	}
	if !opts.snapshot.Settings.AntigravityIdleWake.Value {
		return checked, agyReasonOff
	}
	env, ok := readAgyEnv(os.Getenv)
	if !ok {
		return checked, agyReasonNoChat
	}
	service, err := opts.service()
	if err != nil {
		return checked, agyReasonCannot
	}
	owner := service.Store.CallerOwner(agyKind)
	if owner == nil {
		return checked, agyReasonNoOwner
	}
	exe, err := checkAgyExe(env.exe, func() (string, error) { return procwatch.Executable(owner.PID) })
	if err != nil {
		return checked, agyReasonExe
	}
	env.exe = exe
	return agyChecked{env: env, owner: owner}, ""
}

// runAgyStart is "agy-listen --start": check, start the helper, wait for it.
func runAgyStart(opts *commandOptions, cmd *cobra.Command) error {
	out := cmd.OutOrStdout()
	fail := func(reason string) error {
		_, _ = fmt.Fprintln(out, agyFailedLine, reason)
		return errReported
	}
	checked, reason := checkAgyStart(opts, "--start")
	if reason != "" {
		return fail(reason)
	}
	reply, helper, err := startAgyHelper(cmd.Context(), opts, checked.env)
	if err != nil {
		return fail(agyReasonCannot)
	}
	defer reply.Close() //nolint:errcheck // The read end is only used for one line.
	if ready, reason := finishAgyStart(reply, helper, opts.snapshot.Settings.AntigravityHelperStartWait.Value); !ready {
		return fail(reason)
	}
	_, _ = fmt.Fprintln(out, agyReadyLine)
	return nil
}

// finishAgyStart waits for the helper's one line. A helper that is not ready (it
// reported a failure, said something else, or said nothing in time) is killed with
// its whole group; a ready helper is let go. The wait ends as soon as the helper
// reports.
func finishAgyStart(reply *os.File, helper *exec.Cmd, wait time.Duration) (ready bool, reason string) {
	if err := reply.SetReadDeadline(time.Now().Add(wait)); err != nil {
		_ = platform.KillGroup(helper.Process.Pid)
		return false, agyReasonCannot
	}
	line, readErr := bufio.NewReader(io.LimitReader(reply, 256)).ReadString('\n')
	ready, reason = agyStartAnswer(line, readErr)
	if !ready {
		_ = platform.KillGroup(helper.Process.Pid)
		return false, reason
	}
	_ = helper.Process.Release()
	return true, ""
}

// agyStartAnswer reads the one line that the helper reports to --start. Only
// "armed" and a failure with one of the known reasons are believed; anything
// else, or no line at all, gets a fixed reason of its own.
func agyStartAnswer(line string, readErr error) (ready bool, reason string) {
	line = strings.TrimSpace(line)
	switch {
	case line == "armed":
		return true, ""
	case strings.HasPrefix(line, "failed ") && slices.Contains(agyKnownReasons, strings.TrimPrefix(line, "failed ")):
		return false, strings.TrimPrefix(line, "failed ")
	case readErr != nil && line == "":
		return false, agyReasonTooLate
	}
	return false, agyReasonCannot
}

// agyHelperEnv is the whole environment of the helper: the home folder (the
// binary needs it to find its folders) and the four variables of the chat.
func agyHelperEnv(home string, env agyEnv) []string {
	return []string{"HOME=" + home, envConversation + "=" + env.conversationID, envAddress + "=" + env.address, envCSRF + "=" + env.csrf, envAgentAPIExe + "=" + env.exe}
}

// agyHelperCommand is the helper's process before it starts: this program with
// the fixed arguments of its own command line, the minimal environment, in a
// session of its own. It outlives the command that starts it and that command's
// context. The caller gives it its standard output and starts it.
func agyHelperCommand(ctx context.Context, opts *commandOptions, self string, env agyEnv) *exec.Cmd {
	helper := exec.CommandContext(context.WithoutCancel(ctx), self, agyCommand(opts, "--serve")...) //nolint:gosec // G204: this program with the fixed arguments of its own command line.
	helper.Env = agyHelperEnv(os.Getenv("HOME"), env)
	helper.Dir = "/"
	platform.DetachChild(helper)
	return helper
}

// startAgyHelper starts "--serve" in a session of its own. It gets the four
// variables of the chat and a pipe as its standard output, and nothing else.
func startAgyHelper(ctx context.Context, opts *commandOptions, env agyEnv) (*os.File, *exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	read, write, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	helper := agyHelperCommand(ctx, opts, self, env)
	helper.Stdout = write
	err = helper.Start()
	_ = write.Close()
	if err != nil {
		_ = read.Close()
		return nil, nil, err
	}
	return read, helper, nil
}

// newAgyReporter returns the function that reports once to --start. After the
// line it calls silence: nothing reads the pipe any more, and a later write to it
// would end the helper with a signal.
func newAgyReporter(out io.Writer, silence func() error) func(line string) {
	reported := false
	return func(line string) {
		if reported {
			return
		}
		reported = true
		_, _ = fmt.Fprintln(out, line)
		_ = silence()
	}
}

// runAgyServe is the helper. It reports once to --start on its standard output.
func runAgyServe(opts *commandOptions, cmd *cobra.Command) error {
	// The helper reports to --start on its standard output, which --start made a
	// pipe. Descriptors above 2 are not used for this: a process that was not given
	// one finds its own runtime descriptors there.
	if !platform.FDIsPipe(int(os.Stdout.Fd())) {
		return errors.New("agy-listen --serve is started by agy-listen --start, with its output to a pipe")
	}
	report := newAgyReporter(os.Stdout, platform.SilenceStdout)
	checked, reason := checkAgyStart(opts, "--serve")
	if reason != "" {
		report("failed " + reason)
		return errReported
	}
	adapter, err := opts.registry.Lookup(agyKind)
	if err != nil {
		report("failed " + agyReasonCannot)
		return errReported
	}
	listener, ok := adapter.(agent.WakeListener)
	if !ok {
		report("failed " + agyReasonCannot)
		return errReported
	}
	service, err := opts.service()
	if err != nil {
		report("failed " + agyReasonCannot)
		return errReported
	}
	actor := agyKind + ":" + checked.env.conversationID
	runtime, err := service.Store.TrackRuntime("agy_listener", actor)
	if err == nil {
		defer runtime.Close() //nolint:errcheck // Stale runtime records can be pruned after shutdown.
	}
	acquire := func() (agent.WakeLease, error) {
		lease, err := service.AcquireListenerLeaseByConversation(agyKind, checked.env.conversationID)
		if err != nil {
			return nil, err
		}
		return lease, nil
	}
	owner := *checked.owner
	err = listener.ListenWake(cmd.Context(), acquire, agent.WakeOptions{
		Env:        agent.WakeEnv{Exe: checked.env.exe, ConversationID: checked.env.conversationID, Address: checked.env.address, CSRF: checked.env.csrf},
		OwnerAlive: func() bool { return service.Store.OwnerAlive(owner) },
		Enabled:    func() bool { return agyWakeEnabled(opts) },
		Ready:      func() error { report("armed"); return nil },
		PerHour:    opts.snapshot.Settings.AntigravityWakesPerHour.Value,
	})
	if err != nil {
		report("failed " + agyFixedReason(err))
	}
	var stop *agent.StopError
	if err == nil || errors.As(err, &stop) {
		return nil
	}
	return errReported
}

// agyWakeEnabled reads the setting again. A file that cannot be read now does not
// turn the helper off: the last good answer stands.
func agyWakeEnabled(opts *commandOptions) bool {
	snapshot, err := config.Load(opts.configInputs())
	return err != nil || snapshot.Settings.AntigravityIdleWake.Value
}
