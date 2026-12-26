package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/change"
	"github.com/crazyuploader/watchtidy/internal/config"
	"github.com/crazyuploader/watchtidy/internal/history"
	"github.com/crazyuploader/watchtidy/internal/plan"
	"github.com/crazyuploader/watchtidy/internal/report"
	"github.com/crazyuploader/watchtidy/internal/service"
)

const defaultPlan = "watchtidy-plan.yaml"

// applyOptions are the flags that apply and undo share.
type applyOptions struct {
	dryRun, yes, all, noBrowser, undo bool
}

func (o *applyOptions) flags(flags *pflag.FlagSet) {
	flags.BoolVarP(&o.dryRun, "dry-run", "n", false, "only show what would change")
	flags.BoolVar(&o.yes, "yes", false, "don't ask before the changes")
	flags.BoolVar(&o.all, "all", false, "show every title instead of the first ten")
	flags.BoolVar(&o.noBrowser, "no-browser", false, "print the sign-in link without opening it")
}

func newApply(env Env) *cobra.Command {
	var o applyOptions
	cmd := &cobra.Command{
		Use:   "apply [plan]",
		Short: "Carry out a plan (changes your accounts)",
		Long: "Carries out what you selected in a plan. It first shows what will change and asks you. Then\n" +
			"it saves an undo file, starts with one small title, and checks the result before the rest.",
		Example: `  watchtidy apply --dry-run
  watchtidy apply
  watchtidy apply simkl.yaml`,
		Args: usage(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.apply(cmd, append(args, defaultPlan)[0], o)
		},
	}
	o.flags(cmd.Flags())
	return cmd
}

func newUndo(env Env) *cobra.Command {
	o := applyOptions{undo: true}
	cmd := &cobra.Command{
		Use:     "undo <undo file>",
		Short:   "Reverse what apply did (changes your accounts)",
		Example: `  watchtidy undo watchtidy-undo-20250314-093012.yaml`,
		Args:    usage(cobra.ExactArgs(1)),
		RunE:    func(cmd *cobra.Command, args []string) error { return env.apply(cmd, args[0], o) },
	}
	o.flags(cmd.Flags())
	return cmd
}

func (e Env) apply(cmd *cobra.Command, path string, o applyOptions) error {
	changes, err := load(path, o.undo)
	if err != nil {
		return err
	}
	if !o.dryRun && !o.yes && e.Ask == nil {
		return errors.New("there is no terminal to ask you, so use --yes to go ahead or --dry-run to only look")
	}
	configPath, err := cmd.Flags().GetString("config")
	if err != nil {
		return err
	}
	settings := pflag.NewFlagSet("", pflag.ContinueOnError)
	config.Flags(settings) // the plan names the services, so there are no flags for them
	c, err := config.Load(configPath, settings)
	if err != nil {
		return err
	}
	if o.noBrowser {
		e.Open = nil
	}

	ctx := cmd.Context()
	names := servicesOf(changes)
	accounts, err := e.open(ctx, c, names, !o.dryRun)
	defer func() { e.signOut(ctx, accounts) }()
	if err != nil {
		return err
	}
	libraries, err := e.read(ctx, names, accounts)
	if err != nil {
		return err
	}
	undo := undoFile{path: undoName(filepath.Dir(path))}
	runner := &change.Runner{
		Accounts: map[string]service.Account{}, Current: map[string]history.Library{},
		Undo: o.undo, Save: undo.save, Say: e.say, Second: e.Second,
	}
	for i, library := range libraries {
		runner.Accounts[library.Service], runner.Current[library.Service] = accounts[i], library
	}
	steps, skipped := runner.Prepare(changes)
	if err := e.preview(cmd, steps, skipped, o.all); err != nil {
		return err
	}
	total := 0
	for _, step := range steps {
		total += len(step.Plays)
	}
	out := cmd.OutOrStdout()
	switch {
	case total == 0:
		_, err := fmt.Fprintln(out, "There is nothing left to change.")
		return err
	case o.dryRun:
		_, err := fmt.Fprintln(out, "This was a dry run, so nothing was changed.")
		return err
	case !o.yes:
		if err := e.confirm(ctx, total); err != nil {
			return err
		}
	}
	return e.run(cmd, runner, steps, &undo, o)
}

func (e Env) run(cmd *cobra.Command, runner *change.Runner, steps []change.Step, undo *undoFile, o applyOptions) error {
	result, err := runner.Run(cmd.Context(), steps)
	out := cmd.OutOrStdout()
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(out, format, args...) }
	options := report.Options{All: o.all, Location: e.Location}
	list := func(name string, changes []plan.Change) {
		plays := make([]history.Play, 0, len(changes))
		for _, c := range changes {
			plays = append(plays, c.Play)
		}
		if len(plays) > 0 {
			_ = report.List(out, report.Section{Name: name, Items: audit.Items(plays), Warn: true}, options)
		}
	}

	say("Changed %s.\n", report.Plural(result.Done, "play"))
	if result.Unsure > 0 {
		say("%s may have changed as well, but watchtidy couldn't check it. Wait a few minutes before you run it again.\n", report.Plural(result.Unsure, "play"))
	}
	printSkipped(out, result.Skipped)
	list("Didn't work, or isn't visible yet", result.Failed)
	list("Changed without being in your plan", result.Surprises)
	if undo.exists {
		say("To reverse the changes: watchtidy undo %s\n", undo.path)
	}
	switch {
	case err != nil:
		return fmt.Errorf("stopped: %w", err)
	case len(result.Failed) > 0:
		return fmt.Errorf("%s could not be changed. The service may not know them, so delete them from the plan if you try again", report.Plural(len(result.Failed), "play"))
	}
	return nil
}

func printSkipped(w io.Writer, skipped []change.Skip) {
	verbs := map[plan.Action]string{plan.Remove: "Not removed from", plan.Copy: "Not added to"}
	for _, skip := range skipped {
		_, _ = fmt.Fprintf(w, "  %s %s: %s, %s\n", verbs[skip.Do], skip.Service, report.Plural(skip.Plays, "play"), skip.Reason)
	}
}

// load reads the file and returns what is selected in it.
func load(path string, undo bool) ([]plan.Change, error) {
	file, err := os.Open(path) //nolint:gosec // the user named it
	if err != nil {
		return nil, fmt.Errorf("open the plan: %w", err)
	}
	defer file.Close() //nolint:errcheck // we only read from it
	p, err := plan.Load(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	switch {
	case undo && !p.Undo:
		return nil, fmt.Errorf("%s is a plan and not an undo file. Use: watchtidy apply %s", path, path)
	case !undo && p.Undo:
		return nil, fmt.Errorf("%s is an undo file. Use: watchtidy undo %s", path, path)
	}
	changes := p.Changes()
	if len(changes) == 0 {
		return nil, fmt.Errorf("nothing is selected in %s. Set \"do\" to remove or copy for the groups that you want to change", path)
	}
	return changes, nil
}

// servicesOf returns the names in the config of the services that will change.
func servicesOf(changes []plan.Change) []string {
	return slices.DeleteFunc(config.Names(), func(name string) bool {
		return !slices.ContainsFunc(changes, func(c plan.Change) bool { return strings.EqualFold(c.Service, name) })
	})
}

func (e Env) preview(cmd *cobra.Command, steps []change.Step, skipped []change.Skip, all bool) error {
	out := cmd.OutOrStdout()
	options := report.Options{All: all, Location: e.Location}
	for _, step := range steps {
		name := "Remove from " + step.Service
		if step.Do == plan.Copy {
			name = "Add to " + step.Service
		}
		if err := report.List(out, report.Section{Name: name, Items: audit.Items(step.Plays), Warn: step.Do == plan.Remove}, options); err != nil {
			return err
		}
	}
	printSkipped(out, skipped)
	for _, warning := range warnings(steps) {
		if _, err := fmt.Fprintln(out, "  Warning: "+warning); err != nil {
			return err
		}
	}
	return nil
}

// warnings returns what undo can't bring back.
func warnings(steps []change.Step) []string {
	removed, added, undated := 0, 0, map[string]int{}
	for _, step := range steps {
		for _, play := range step.Plays {
			film := step.Service == "SIMKL" && play.Kind == history.Film
			switch {
			case film && step.Do == plan.Remove:
				removed++
			case film:
				added++
			}
			if step.Do == plan.Remove && step.Service != "Trakt" && play.At.IsZero() {
				undated[step.Service]++
			}
		}
	}
	var out []string
	if removed > 0 {
		out = append(out, "SIMKL deletes the whole entry of a film, with its rating and rewatches. Undo only brings back the date.")
	}
	if added > 0 {
		out = append(out, "if you undo a film on SIMKL, SIMKL deletes its whole entry, even if it was on another list or had a rating before.")
	}
	for _, name := range []string{"SIMKL", "MDBList"} {
		if undated[name] > 0 {
			out = append(out, fmt.Sprintf("undo can't bring back %s without a date on %s.", report.Plural(undated[name], "play"), name))
		}
	}
	return out
}

func (e Env) confirm(ctx context.Context, total int) error {
	word := fmt.Sprintf("change %d", total)
	answer, err := e.Ask(ctx, fmt.Sprintf("Type %q to go on: ", word), false)
	if err != nil {
		return fmt.Errorf("ask before the changes: %w", err)
	}
	if strings.TrimSpace(answer) != word {
		return errors.New("you didn't confirm, so nothing was changed")
	}
	return nil
}

// undoName returns a name in the folder that is still free.
func undoName(folder string) string {
	name := filepath.Join(folder, "watchtidy-undo-"+time.Now().Format("20060102-150405"))
	free := name + ".yaml"
	for i := 2; ; i++ {
		if _, err := os.Lstat(free); err != nil {
			return free
		}
		free = fmt.Sprintf("%s-%d.yaml", name, i)
	}
}

// undoFile keeps the file that reverses the changes.
type undoFile struct {
	path   string
	exists bool
}

// save replaces the file in one step, so that there is always a complete one.
func (u *undoFile) save(p plan.File) error {
	if len(p.Groups) == 0 {
		if !u.exists {
			return nil
		}
		u.exists = false
		return os.Remove(u.path)
	}
	file, err := os.CreateTemp(filepath.Dir(u.path), ".watchtidy-undo-*") // only the user can read it
	if err != nil {
		return err
	}
	err = cmp.Or(p.Write(file), file.Sync())
	if err := errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	if err := os.Rename(file.Name(), u.path); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	u.exists = true
	return nil
}
