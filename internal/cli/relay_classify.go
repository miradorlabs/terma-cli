package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
)

func (app *App) newRelayClassifyCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "classify",
		Short:  "Classify attribute keys as the relay's content policy treats them",
		Args:   cobra.NoArgs,
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			data, err := io.ReadAll(cmd.InOrStdin())
			if err != nil {
				return err
			}
			var queries []relay.FieldQuery
			if err := json.Unmarshal(data, &queries); err != nil {
				return fmt.Errorf("want a JSON array of attribute keys on stdin: %w", err)
			}
			for _, q := range queries {
				if !slices.Contains([]relay.FieldSite{relay.SiteRecord, relay.SiteResource, relay.SiteEvent, relay.SiteMetric}, q.Site) {
					return fmt.Errorf("%q sits nowhere the relay knows: %q", q.Key, q.Site)
				}
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(relay.Classify(app.agents.With[shape.Capturer](), queries))
		},
	}
}
