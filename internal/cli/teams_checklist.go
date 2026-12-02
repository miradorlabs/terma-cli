package cli

import (
	"cmp"
	"errors"
	"strings"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/ui/prompt"
)

func pickerDetail(description, note string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(description), " ") + note)
}

const (
	defaultDetail   = "Collects every session no other project lists, including sessions outside git."
	defaultAlwaysOn = "your default project always stays selected"
)

const teamPickerTitle = "Where do you want to send your session data?"

func teamsForm(v teamsView) (*prompt.Form, []int) {
	form := &prompt.Form{Title: teamPickerTitle}
	var slots []int
	if len(v.Projects) == 0 && v.Unlisted != "" {
		form.Items = append(form.Items, prompt.Item{Label: "(no projects listed)", Kind: prompt.Check, Disabled: true, Reason: v.Unlisted})
		return form, []int{-1}
	}
	for j, t := range v.Projects {
		item := prompt.Item{Label: cmp.Or(t.Name, t.ID), Detail: pickerDetail(t.Description, teamStateNote(t)), Kind: prompt.Check, Selected: t.Selected}
		if t.Default {
			item.Detail = pickerDetail(cmp.Or(t.Description, defaultDetail), teamStateNote(t))
			if t.Selected {
				item.Disabled, item.Reason = true, defaultAlwaysOn
			}
		}
		if t.Unreadable != "" && !t.Selected {
			item.Disabled, item.Reason = true, t.Unreadable
		}
		form.Items, slots = append(form.Items, item), append(slots, j)
	}
	return form, slots
}

func checklistDiff(v teamsView, slots []int, result []prompt.Item, base teamsFlags) teamsFlags {
	for k, j := range slots {
		if j < 0 || k >= len(result) {
			continue
		}
		switch t := v.Projects[j]; {
		case result[k].Selected && !t.Selected:
			base.selects = append(base.selects, t.ID)
		case !result[k].Selected && t.Selected:
			base.deselects = append(base.deselects, t.EnrollmentID)
		}
	}
	return base
}

func (app *App) runTeamsChecklist(cmd *cobra.Command, cfg *config.Config, st routing.State, v teamsView, f teamsFlags) (teamsView, error) {
	form, slots := teamsForm(v)
	if len(form.Items) == 0 {
		return v, nil
	}
	run := app.runForm
	if run == nil {
		run = prompt.Run
	}
	result, err := run(form)
	if errors.Is(err, prompt.ErrCancelled) {
		return teamsView{}, errCancelled
	}
	if err != nil {
		return teamsView{}, err
	}
	if ff := checklistDiff(v, slots, result, f); ff.changes() {
		return app.applyTeamsWithView(cmd, cfg, st, v, true, ff)
	}
	return v, nil
}
