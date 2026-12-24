package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/waywalkerxp/forgego/internal/pipeline"
)

func newRunCmd(app *appContext) *cobra.Command {
	var (
		skipSettle bool
		noShelve   bool
	)

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Execute a one-shot unattended pipeline pass",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := app.openStore(cmd.Context())
			if err != nil {
				return fmt.Errorf("opening store: %w", err)
			}
			defer st.Close()

			p := pipeline.New(app.cfg, st, app.logger)
			summary, err := p.Run(cmd.Context(), pipeline.RunOptions{
				SkipSettle:    skipSettle,
				DisableShelve: noShelve,
			})
			if err != nil {
				return err
			}

			var converted, shelved, conflicts int
			for _, r := range summary.Results {
				if r.Converted {
					converted++
				}
				if r.Shelved {
					shelved++
				}
				if r.DuplicateConflict {
					conflicts++
				}
			}

			return writeLine(
				cmd.OutOrStdout(),
				"forge run complete: processed=%d converted=%d shelved=%d duplicates=%d unsettled=%d errors=%d",
				len(summary.Results),
				converted,
				shelved,
				conflicts,
				len(summary.Unsettled),
				len(summary.Errors),
			)
		},
	}

	cmd.Flags().BoolVar(&skipSettle, "skip-settle", false, "skip file stability and minimum-age settle checks")
	cmd.Flags().BoolVar(&noShelve, "no-shelve", false, "stop after conversion and tagging without shelving into library_dir")

	return cmd
}
