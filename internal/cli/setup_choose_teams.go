package cli

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/ui/prompt"
)

func (app *App) chooseSetupTeams(cmd *cobra.Command, disc *setupDiscovery, assumeYes bool) error {
	if disc.scoped || !slices.ContainsFunc(disc.teams, func(dt discoveredTeam) bool { return !dt.team.Personal }) {
		return nil
	}
	rerun := disc.baseline.found && disc.baseline.sameAccount && len(disc.baseline.state.Teams) > 0
	keep := make([]bool, len(disc.teams))
	for i, dt := range disc.teams {
		keep[i] = !rerun || dt.team.Personal || slices.ContainsFunc(disc.baseline.state.Teams, func(t routing.Team) bool { return t.TeamID == dt.team.TeamID })
	}
	canAsk := app.canAsk
	if canAsk == nil {
		canAsk = canPrompt
	}
	if !assumeYes && canAsk() {
		order := make([]int, 0, len(disc.teams))
		for i, dt := range disc.teams {
			if dt.team.Personal {
				order = append(order, i)
			}
		}
		for i, dt := range disc.teams {
			if !dt.team.Personal {
				order = append(order, i)
			}
		}
		form := &prompt.Form{Title: teamPickerTitle}
		for _, i := range order {
			dt := disc.teams[i]
			item := prompt.Item{Label: dt.teamName, Detail: pickerDetail(dt.description, ""), Kind: prompt.Check, Selected: keep[i]}
			if dt.team.Personal {
				item.Detail = pickerDetail(cmp.Or(dt.description, defaultDetail), "")
				item.Selected, item.Disabled, item.Reason = true, true, defaultAlwaysOn
			}
			form.Items = append(form.Items, item)
		}
		fmt.Fprintln(cmd.OutOrStdout())
		result, err := app.runForm(form)
		if errors.Is(err, prompt.ErrCancelled) {
			return errCancelled
		}
		if err != nil {
			return err
		}
		for k, i := range order {
			keep[i] = disc.teams[i].team.Personal || k < len(result) && result[k].Selected
		}
	}
	disc.untick = map[string]bool{}
	for i, dt := range disc.teams {
		if !keep[i] {
			disc.untick[dt.team.TeamID] = true
		}
	}
	disc.teams = slices.DeleteFunc(disc.teams, func(dt discoveredTeam) bool { return disc.untick[dt.team.TeamID] })
	if len(disc.teams) == 0 {
		return errors.New("no project chosen: run `terma setup` again and tick at least one")
	}
	return nil
}
