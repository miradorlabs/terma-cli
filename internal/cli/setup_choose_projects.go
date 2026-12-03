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

func (app *App) chooseSetupProjects(cmd *cobra.Command, disc *setupDiscovery, assumeYes bool) error {
	if disc.scoped || !slices.ContainsFunc(disc.projects, func(dt discoveredProject) bool { return !dt.project.Personal }) {
		return nil
	}
	rerun := disc.baseline.found && disc.baseline.sameAccount && len(disc.baseline.state.Projects) > 0
	keep := make([]bool, len(disc.projects))
	for i, dt := range disc.projects {
		keep[i] = !rerun || slices.ContainsFunc(disc.baseline.state.Projects, func(t routing.Project) bool { return t.ProjectID == dt.project.ProjectID })
	}
	canAsk := app.canAsk
	if canAsk == nil {
		canAsk = canPrompt
	}
	if !assumeYes && canAsk() {
		form := &prompt.Form{Title: projectPickerTitle}
		solo := func(dt discoveredProject) bool {
			return dt.project.Personal && !slices.ContainsFunc(disc.projects, func(o discoveredProject) bool {
				return o.project.OrganizationID == dt.project.OrganizationID && o.project.ProjectID != dt.project.ProjectID
			})
		}
		var order []int
		for i, dt := range disc.projects {
			if solo(dt) {
				order = append(order, i)
			}
		}
		for i, dt := range disc.projects {
			if !solo(dt) {
				order = append(order, i)
			}
		}
		prevOrg := ""
		for _, i := range order {
			dt := disc.projects[i]
			item := prompt.Item{Label: dt.projectName, Detail: pickerDetail(dt.description, ""), Kind: prompt.Check, Selected: keep[i]}
			switch {
			case solo(dt):
				item.Label, item.Heading = personalLabel, personalHeading
				item.Detail = pickerDetail(cmp.Or(dt.description, personalDetail), "")
			case dt.project.OrganizationID != prevOrg:
				item.Heading, prevOrg = dt.orgName, dt.project.OrganizationID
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
			keep[i] = k < len(result) && result[k].Selected
		}
	}
	disc.untick = map[string]bool{}
	for i, dt := range disc.projects {
		if !keep[i] {
			disc.untick[dt.project.ProjectID] = true
		}
	}
	disc.projects = slices.DeleteFunc(disc.projects, func(dt discoveredProject) bool { return disc.untick[dt.project.ProjectID] })
	if len(disc.projects) == 0 {
		return errors.New("no project chosen: run `terma setup` again and tick at least one")
	}
	return nil
}
