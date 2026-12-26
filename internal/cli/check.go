package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/config"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/report"
	"github.com/crazyuploader/watchtidy/internal/service"
)

const signOutTime = 15 * time.Second

func newCheck(env Env) *cobra.Command {
	var output string
	var all, browse, noBrowser bool
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Compare your services and show what looks wrong (changes nothing)",
		Example: `  watchtidy check
  watchtidy check --tui
  watchtidy check --services trakt,mdblist --all
  watchtidy check --output json > report.json`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "text" && output != "json" {
				return usageError{fmt.Errorf("unknown output %q, use text or json", output)}
			}
			if browse && cmd.Flags().Changed("output") {
				return usageError{errors.New("use --tui or --output, not both")}
			}
			if browse && env.Browse == nil {
				return errors.New("--tui needs a terminal")
			}
			result, err := env.audit(cmd, noBrowser)
			if err != nil {
				return err
			}
			switch {
			case browse:
				return env.Browse(cmd.Context(), result)
			case output == "json":
				return report.JSON(cmd.OutOrStdout(), result)
			default:
				return report.Text(cmd.OutOrStdout(), result, report.Options{All: all, Location: env.Location})
			}
		},
	}
	flags := cmd.Flags()
	config.Flags(flags)
	flags.StringVarP(&output, "output", "o", "text", "text or json")
	flags.BoolVar(&all, "all", false, "show every title instead of the first ten")
	flags.BoolVar(&browse, "tui", false, "browse the result in a full-screen view")
	flags.BoolVar(&noBrowser, "no-browser", false, "print the sign-in link without opening it")
	return cmd
}

// audit reads the services that the flags and the config name, and compares them.
func (e Env) audit(cmd *cobra.Command, noBrowser bool) (audit.Report, error) {
	path, err := cmd.Flags().GetString("config")
	if err != nil {
		return audit.Report{}, err
	}
	c, err := config.Load(path, cmd.Flags())
	if err != nil {
		return audit.Report{}, err
	}
	if noBrowser {
		e.Open = nil
	}
	return e.check(cmd.Context(), c)
}

func (e Env) check(ctx context.Context, c config.Config) (audit.Report, error) {
	// The primary goes first. The rest keep their order.
	names := append([]string{c.Primary}, slices.DeleteFunc(slices.Clone(c.Services), func(name string) bool { return name == c.Primary })...)
	accounts, err := e.open(ctx, c, names, false)
	defer func() { e.signOut(ctx, accounts) }()
	if err != nil {
		return audit.Report{}, err
	}
	libraries, err := e.read(ctx, names, accounts)
	if err != nil {
		return audit.Report{}, err
	}
	return audit.Check(libraries[0], libraries[1:], c.BulkMin), nil
}

// open signs in to the services. The caller has to sign out, even after an error.
func (e Env) open(ctx context.Context, c config.Config, names []string, write bool) ([]service.Account, error) {
	c.Services = names
	if err := e.complete(ctx, &c); err != nil {
		return nil, err
	}
	accounts := make([]service.Account, 0, len(names))
	for _, name := range names { // one at a time, since the user has to approve each
		account, err := e.signIn(ctx, name, c, write)
		if err != nil {
			return accounts, err
		}
		if e.Wrap != nil {
			account = e.Wrap(account)
		}
		accounts = append(accounts, account)
	}
	return accounts, nil
}

func (e Env) read(ctx context.Context, names []string, accounts []service.Account) ([]history.Library, error) {
	e.say("Reading %s.\n", strings.Join(names, ", "))
	libraries := make([]history.Library, len(accounts))
	group, groupCtx := errgroup.WithContext(ctx)
	for i, account := range accounts {
		group.Go(func() (err error) {
			// A panic here would end the program before it can sign out.
			defer func() {
				if crash := recover(); crash != nil {
					err = fmt.Errorf("internal error while reading %s: %v\n%s", names[i], crash, debug.Stack())
				}
			}()
			libraries[i], err = account.Read(groupCtx)
			return err
		})
	}
	return libraries, group.Wait()
}

func (e Env) signIn(ctx context.Context, name string, c config.Config, write bool) (service.Account, error) {
	options := service.Options{
		Version: e.Version, Write: write, API: e.Endpoints[name], Auth: e.Endpoints[name], Second: e.Second,
		Approve: func(a service.Approval) {
			e.say("Allow access to %s: open %s and enter %s\n", a.Service, history.Clean(a.URL), history.Clean(a.Code))
			if e.Open != nil && e.Open(ctx, a.URL) != nil {
				e.say("Could not open the browser. Please open the link yourself.\n")
			}
		},
	}
	switch name {
	case config.Trakt:
		return service.NewTrakt(ctx, c.Trakt.ClientID, options)
	case config.SIMKL:
		return service.NewSIMKL(ctx, c.SIMKL.ClientID, options)
	default:
		return service.NewMDBList(c.MDBList.APIKey, options), nil
	}
}

// signOut also has to work after Ctrl+C, when ctx is already canceled.
func (e Env) signOut(ctx context.Context, accounts []service.Account) {
	if ctx.Err() != nil && len(accounts) > 0 {
		e.say("Signing out. Press Ctrl+C again to skip this.\n")
	}
	for _, account := range accounts {
		// Each one gets its own time, so that a stuck service can't block the next.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cmp.Or(e.SignOutTime, signOutTime))
		err := account.Close(ctx)
		cancel()
		if err != nil {
			e.say("Warning: %v. You can revoke access on the website.\n", err)
		}
	}
}

// complete prompts for missing credentials.
func (e Env) complete(ctx context.Context, c *config.Config) error {
	for _, need := range []struct {
		service, what, page, key string
		secret                   bool
		value                    *string
	}{
		{config.Trakt, "Trakt client ID", "https://developer.trakt.tv/apps", "trakt.client_id", false, &c.Trakt.ClientID},
		{config.SIMKL, "SIMKL client ID", "https://simkl.com/settings/developer/", "simkl.client_id", false, &c.SIMKL.ClientID},
		{config.MDBList, "MDBList API key", "https://mdblist.com/preferences", "mdblist.api_key", true, &c.MDBList.APIKey},
	} {
		if *need.value != "" || !slices.Contains(c.Services, need.service) {
			continue
		}
		if e.Ask != nil {
			answer, err := e.Ask(ctx, fmt.Sprintf("%s (%s): ", need.what, need.page), need.secret)
			if err != nil {
				return fmt.Errorf("ask for the %s: %w", need.what, err)
			}
			*need.value = strings.TrimSpace(answer)
		}
		if *need.value == "" {
			return fmt.Errorf("the %s is missing. Get it at %s, then set %s in the config file or %s", need.what, need.page,
				need.key, "WATCHTIDY_"+strings.ToUpper(strings.ReplaceAll(need.key, ".", "_")))
		}
	}
	return nil
}

// say prints to stderr, to keep stdout clean for the report.
func (e Env) say(format string, args ...any) {
	_, _ = fmt.Fprintf(e.Err, format, args...)
}
