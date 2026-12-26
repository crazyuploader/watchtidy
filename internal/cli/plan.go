package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/crazyuploader/watchtidy/internal/audit"
	"github.com/crazyuploader/watchtidy/internal/config"
	"github.com/crazyuploader/watchtidy/internal/plan"
)

func newPlan(env Env) *cobra.Command {
	var path, from string
	var noBrowser bool
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Write the differences to a file where you decide what to do (changes nothing)",
		Example: `  watchtidy plan
  watchtidy plan --file simkl.yaml --services trakt,simkl
  watchtidy plan --from report.json`,
		Args: usage(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			for _, name := range []string{"primary", "services", "bulk-min"} {
				if from != "" && cmd.Flags().Changed(name) {
					return usageError{fmt.Errorf("the report has its own services, so --%s doesn't work with --from", name)}
				}
			}
			// Say this before the user has to sign in.
			if _, err := os.Lstat(path); err == nil {
				return fmt.Errorf("%s already exists. Move it, or choose another name with --file", path)
			}
			result, err := env.source(cmd, from, noBrowser)
			if err != nil {
				return err
			}
			file := plan.New(result, env.Location)
			if len(file.Groups) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "Your services agree, so there is nothing to plan.")
				return err
			}
			if err := create(path, file); err != nil {
				return err
			}
			groups := "1 group"
			if len(file.Groups) > 1 {
				groups = fmt.Sprintf("%d groups", len(file.Groups))
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s of changes to %s. Nothing is selected yet.\n"+
				"Open the file and set \"do\" for each group that you want to change. Then run: watchtidy apply %s\n", groups, path, path)
			return err
		},
	}
	flags := cmd.Flags()
	config.Flags(flags)
	flags.StringVarP(&path, "file", "f", defaultPlan, "file to write")
	flags.StringVar(&from, "from", "", `use a report from "check --output json" instead of reading your services`)
	flags.BoolVar(&noBrowser, "no-browser", false, "print the sign-in link without opening it")
	return cmd
}

func (e Env) source(cmd *cobra.Command, from string, noBrowser bool) (audit.Report, error) {
	if from == "" {
		return e.audit(cmd, noBrowser)
	}
	file, err := os.Open(from) //nolint:gosec // the user named it
	if err != nil {
		return audit.Report{}, fmt.Errorf("open the report: %w", err)
	}
	defer file.Close() //nolint:errcheck // we only read from it
	var r audit.Report
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&r) != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) || r.Version != audit.Version || len(r.Services) == 0 || r.Services[0].Name != r.Primary {
		return audit.Report{}, fmt.Errorf("%s is not a report from this version of watchtidy. Make a new one with: watchtidy check --output json", from)
	}
	return r, nil
}

// create writes a new file that only the user can read.
func create(path string, p plan.File) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the user named it
	if err != nil {
		return fmt.Errorf("create the plan: %w", err)
	}
	if err := errors.Join(p.Write(file), file.Close()); err != nil {
		return errors.Join(err, os.Remove(path)) // half a plan would mislead
	}
	return nil
}
