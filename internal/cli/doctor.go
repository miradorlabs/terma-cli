package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

func (app *App) newDoctorCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Report setup readiness (0.3.x is deprecated; upgrade to the latest terma CLI)",
		Long: `terma 0.3.x (team orgs) has been sunset and telemetry is disabled.

Upgrade to the latest terma CLI for personal orgs, then run ` + "`terma setup`" + `.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			app.renderSunsetDoctor(cmd.OutOrStdout())
			return exitWith(1)
		},
	}
}

// printContext prints doctor's context rows, each with its label, then a blank line.
func printContext(w io.Writer, rows []doctor.Row) {
	if len(rows) == 0 {
		return
	}
	out := style.Highlight(w)
	for _, r := range rows {
		label := ""
		if r.Label != "" {
			label = r.Label + ":"
		}
		fmt.Fprintf(out, "%-13s%s\n", label, r.Value)
	}
	fmt.Fprintln(out)
}
