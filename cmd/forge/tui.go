package main

import (
	"github.com/spf13/cobra"

	"github.com/waywalkerxp/forgego/internal/tui"
)

func newTUICmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Launch the interactive Gruvbox Bubble Tea terminal client",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return tui.Run(cmd.Context(), app.apiClient())
		},
	}
}
