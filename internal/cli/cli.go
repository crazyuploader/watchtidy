// Package cli implements the watchtidy commands.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/service"
)

const (
	exitError  = 1
	exitUsage  = 2
	exitSignal = 128 // plus the number of the signal
)

// Signal is the cause of a context that was canceled by a signal.
type Signal syscall.Signal

func (s Signal) Error() string { return syscall.Signal(s).String() }

// Env holds everything the commands need from the outside, so tests can replace it.
type Env struct {
	In       io.Reader
	Out, Err io.Writer
	Version  string
	Location *time.Location
	// Open opens a URL in the browser.
	Open func(ctx context.Context, url string) error
	// Ask prompts for a missing credential. It is nil if there is no terminal.
	Ask func(ctx context.Context, question string, secret bool) (string, error)
	// Browse shows a report until the user quits. It is nil if there is no terminal.
	Browse func(ctx context.Context, r audit.Report) error
	// The rest is for tests: fake servers, a faster clock and faulty readers.
	Endpoints   map[string]string
	Second      time.Duration
	SignOutTime time.Duration
	Wrap        func(service.Account) service.Account
}

// usageError means the command was typed wrong. It gets its own exit code.
type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

// Run runs one command and returns the exit code.
func Run(ctx context.Context, env Env, args []string) int {
	root := newRoot(env)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		_, _ = fmt.Fprintln(env.Err, "Stopped.")
		stopped, ok := errors.AsType[Signal](context.Cause(ctx))
		if !ok {
			stopped = Signal(syscall.SIGINT)
		}
		return exitSignal + int(stopped)
	}
	_, _ = fmt.Fprintf(env.Err, "Error: %v\n", err)
	if _, ok := errors.AsType[usageError](err); ok {
		return exitUsage
	}
	return exitError
}

func newRoot(env Env) *cobra.Command {
	root := &cobra.Command{
		Use:   "watchtidy",
		Short: "Find wrong entries in your watch history",
		Long: "watchtidy compares your watch history on Trakt, SIMKL and MDBList, and finds shows that\n" +
			"an import or a sync marked as watched when you never saw them.",
		Version:       env.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          usage(cobra.NoArgs),
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.SetIn(env.In)
	root.SetOut(env.Out)
	root.SetErr(env.Err)
	root.SetVersionTemplate("watchtidy {{.Version}}\n")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	root.PersistentFlags().String("config", "", "config file (default: watchtidy/config.yaml in your config folder)")
	root.AddCommand(newCheck(env), newPlan(env), newApply(env), newUndo(env))
	return root
}

// usage turns argument errors into usage errors.
func usage(check cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := check(cmd, args); err != nil {
			return usageError{err}
		}
		return nil
	}
}
