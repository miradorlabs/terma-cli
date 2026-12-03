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

type checklistSlot struct{ org, project int }

func pickerDetail(description, note string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(description), " ") + note)
}

const personalLabel = "Personal"

const (
	personalHeading = "You"
	personalDetail  = "Your own workspace."
)

const projectPickerTitle = "Where do you want to send your session data?"

func projectsForm(v projectsView) (*prompt.Form, []checklistSlot) {
	form := &prompt.Form{Title: projectPickerTitle}
	var slots []checklistSlot
	solo := func(o orgRow) bool { return o.Type == "personal" && len(o.Projects) == 1 }
	order := make([]int, 0, len(v.Organizations))
	for i, o := range v.Organizations {
		if solo(o) {
			order = append(order, i)
		}
	}
	for i, o := range v.Organizations {
		if !solo(o) {
			order = append(order, i)
		}
	}
	for _, i := range order {
		o := v.Organizations[i]
		heading := orgTitle(o)
		if len(o.Projects) == 0 && o.Note != "" {
			form.Items = append(form.Items, prompt.Item{Label: "(no projects listed)", Kind: prompt.Check, Disabled: true, Reason: o.Note, Heading: heading})
			slots = append(slots, checklistSlot{-1, -1})
			continue
		}
		for j, t := range o.Projects {
			item := prompt.Item{Label: cmp.Or(t.Name, t.ID), Detail: pickerDetail(t.Description, projectStateNote(t)), Kind: prompt.Check, Selected: t.Selected, Heading: heading}
			if solo(o) {
				item.Label, item.Heading = personalLabel, personalHeading
				item.Detail = pickerDetail(cmp.Or(t.Description, personalDetail), projectStateNote(t))
			}
			if (t.Unreadable != "" || o.Inaccessible) && !t.Selected {
				item.Disabled, item.Reason = true, cmp.Or(t.Unreadable, o.Note)
			}
			form.Items, slots, heading = append(form.Items, item), append(slots, checklistSlot{i, j}), ""
		}
	}
	return form, slots
}

func checklistDiff(v projectsView, slots []checklistSlot, result []prompt.Item, base projectsFlags) projectsFlags {
	for k, s := range slots {
		if s.org < 0 || k >= len(result) {
			continue
		}
		switch t := v.Organizations[s.org].Projects[s.project]; {
		case result[k].Selected && !t.Selected:
			base.selects = append(base.selects, t.ID)
		case !result[k].Selected && t.Selected:
			base.deselects = append(base.deselects, t.EnrollmentID)
		}
	}
	return base
}

func (app *App) runProjectsChecklist(cmd *cobra.Command, cfg *config.Config, st routing.State, v projectsView, f projectsFlags) (projectsView, error) {
	form, slots := projectsForm(v)
	if len(form.Items) == 0 {
		return v, nil
	}
	run := app.runForm
	if run == nil {
		run = prompt.Run
	}
	result, err := run(form)
	if errors.Is(err, prompt.ErrCancelled) {
		return projectsView{}, errCancelled
	}
	if err != nil {
		return projectsView{}, err
	}
	if ff := checklistDiff(v, slots, result, f); ff.changes() {
		return app.applyProjectsWithView(cmd, cfg, st, v, true, ff)
	}
	return v, nil
}
