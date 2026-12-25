// Command watchtidy finds wrong entries in a watch history.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/browser"
	"github.com/crazyuploader/watchtidy/internal/cli"
	"github.com/crazyuploader/watchtidy/internal/tui"
)

// version is set at build time with -ldflags.
var version string

// buildVersion falls back to what "go install" knows.
func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}

func main() {
	os.Exit(cli.Run(untilSignal(), environment(), os.Args[1:]))
}

// untilSignal returns a context that ends with the first signal, so that the
// program can sign out. A second Ctrl+C ends the program right away. A second
// SIGHUP doesn't, because closing a terminal can send more than one.
func untilSignal() context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		first := <-signals
		signal.Reset(syscall.SIGINT, syscall.SIGTERM)
		if number, ok := first.(syscall.Signal); ok {
			cancel(cli.Signal(number))
			return
		}
		cancel(nil)
	}()
	return ctx
}

func environment() cli.Env {
	env := cli.Env{In: os.Stdin, Out: os.Stdout, Err: os.Stderr, Version: buildVersion(), Location: time.Local, Open: browser.Open}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return env
	}
	env.Ask = ask
	if term.IsTerminal(int(os.Stdout.Fd())) {
		env.Browse = func(ctx context.Context, r audit.Report) error { return tui.Run(ctx, r, time.Local) }
	}
	return env
}

type answer struct {
	text string
	err  error
}

// ask reads one line from the terminal. A read can't be interrupted, so it runs
// in a goroutine that we abandon on Ctrl+C.
func ask(ctx context.Context, question string, secret bool) (string, error) {
	in := int(os.Stdin.Fd())
	state, err := term.GetState(in)
	if err != nil {
		return "", err
	}
	fmt.Fprint(os.Stderr, question)
	answers := make(chan answer, 1)
	go func() {
		if secret {
			text, err := term.ReadPassword(in)
			answers <- answer{string(text), err}
			return
		}
		text, err := bufio.NewReader(os.Stdin).ReadString('\n')
		answers <- answer{text, err}
	}()
	select {
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr)
		return "", errors.Join(ctx.Err(), term.Restore(in, state))
	case a := <-answers:
		if secret {
			fmt.Fprintln(os.Stderr)
		}
		return a.text, a.err
	}
}
