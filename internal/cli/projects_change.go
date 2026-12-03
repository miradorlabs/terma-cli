package cli

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type projectsChange struct {
	untick            []routing.Project
	released          map[string]bool
	ticks             []*tick
	changes, warnings []string
}

func (app *App) applyProjectsWithView(cmd *cobra.Command, cfg *config.Config, st routing.State, v projectsView, listed bool, f projectsFlags) (projectsView, error) {
	ctx := cmd.Context()
	names := loadProjectNames(app.stateDir, cfg.ProfileName)
	ch := &projectsChange{released: map[string]bool{}}

	getClient := sync.OnceValues(func() (*api.Client, error) {
		return app.projectsAPIClient(cfg, st.Account)
	})
	list := func() projectsView {
		if !listed {
			c, cerr := getClient()
			v, listed = app.listProjectsWithClient(ctx, cfg, st, c, cerr), true
			names = loadProjectNames(app.stateDir, cfg.ProfileName)
		}
		return v
	}

	for _, g := range []struct {
		refs []string
		rel  bool
	}{{f.deselects, false}, {f.releases, true}} {
		for _, ref := range g.refs {
			t, err := selectedProject(st, ref, names, list)
			if err != nil {
				return projectsView{}, err
			}
			if state := t.StateAt(time.Now()); g.rel && state != routing.Suspended && state != routing.Refused {
				return projectsView{}, fmt.Errorf("%s is %s, not suspended or refused: `terma projects --deselect %s` unticks it", projectLabel(names, t), strings.ReplaceAll(string(state), "_", " "), quoteArg(ref))
			}
			if !slices.ContainsFunc(ch.untick, func(u routing.Project) bool { return u.EnrollmentID == t.EnrollmentID }) {
				ch.untick, ch.released[t.EnrollmentID] = append(ch.untick, t), g.rel
			}
		}
	}
	if len(f.selects) > 0 {
		c, err := getClient()
		if err != nil {
			return projectsView{}, err
		}
		for _, ref := range f.selects {
			o, t, err := unselectedProject(list(), ref)
			if err != nil {
				return projectsView{}, err
			}
			if slices.ContainsFunc(ch.ticks, func(tk *tick) bool { return tk.project.ProjectID == t.ID }) {
				continue
			}
			tk, err := prepareTick(ctx, c, cfg.AuthURL, o, t)
			if err != nil {
				return projectsView{}, err
			}
			ch.ticks = append(ch.ticks, tk)
		}
	}

	next, err := routing.Update(app.stateDir, cfg.ProfileName, st.ExpectConsent(), func(s *routing.State) error {
		return ch.write(s, time.Now())
	})
	if err != nil {
		return projectsView{}, formatCASConflict(err)
	}
	for _, tk := range ch.ticks {
		if committed, ok := next.Project(tk.enrollment); ok {
			if err := routing.StoreProjectPolicy(app.stateDir, committed); err != nil {
				return projectsView{}, fmt.Errorf("save policy for %s: %w", orgProjectLabel(tk.orgName, tk.projectName), err)
			}
			if r := v.findProject(committed.OrganizationID, committed.ProjectID); r != nil {
				r.Entries, r.Collects, r.GitHooks, r.Unreadable = committed.Policy.Repositories, collectsSummary(committed.Policy, committed.Personal), committed.Policy.GitHooks, ""
			}
		}
		ch.changes = append(ch.changes, "ticked "+orgProjectLabel(tk.orgName, tk.projectName))
		ch.warnings = append(ch.warnings, tk.notes...)
	}
	if listed {
		v.mergeState(next, loadProjectNames(app.stateDir, cfg.ProfileName), time.Now())
	} else {
		c, cerr := getClient()
		v = app.listProjectsWithClient(ctx, cfg, next, c, cerr)
	}
	app.finishUnticks(ch, loadProjectNames(app.stateDir, cfg.ProfileName))
	v.Changes, v.Warnings, v.state = append(v.Changes, ch.changes...), append(v.Warnings, ch.warnings...), next
	return v, nil
}

func formatCASConflict(err error) error {
	switch {
	case errors.Is(err, routing.ErrAccountMismatch):
		return fmt.Errorf("%w: this machine signed in as another account while `terma projects` was running; nothing was changed — run `terma setup`", err)
	case errors.Is(err, routing.ErrStaleGeneration):
		return fmt.Errorf("%w: projects changed while `terma projects` was running; nothing was changed — run `terma projects` again", err)
	}
	return err
}

func (ch *projectsChange) write(s *routing.State, now time.Time) error {
	for _, t := range ch.untick {
		if live, ok := s.Project(t.EnrollmentID); !ok {
			return fmt.Errorf("project %s was unticked meanwhile", t.ProjectID)
		} else if state := live.StateAt(now); ch.released[t.EnrollmentID] && state != routing.Suspended && state != routing.Refused {
			return fmt.Errorf("project %s is now %s, not suspended or refused: `terma projects --deselect %s` unticks it", t.ProjectID, strings.ReplaceAll(string(state), "_", " "), quoteArg(t.ProjectID))
		}
		s.Deselect(t.EnrollmentID)
	}
	for _, tk := range ch.ticks {
		var err error
		if tk.enrollment, err = s.Select(tk.project); err != nil {
			return err
		}
	}
	return nil
}

func (app *App) finishUnticks(ch *projectsChange, names projectNames) {
	for _, t := range ch.untick {
		verb := "unticked "
		if ch.released[t.EnrollmentID] {
			verb = "released "
		}
		ch.changes = append(ch.changes, verb+projectLabel(names, t)+": what was queued for it will be discarded")
	}
}

func matchUniqueRef[T any](k matchKind[T], items []T, ref string, label func(T) string) (int, error) {
	q := strings.TrimSpace(ref)
	var exact []int
	for i := range items {
		if k.id(items[i]) == q {
			return i, nil
		}
		if strings.EqualFold(k.name(items[i]), q) {
			exact = append(exact, i)
		}
	}
	if len(exact) > 1 {
		labels := make([]string, len(exact))
		for i, m := range exact {
			labels[i] = label(items[m])
		}
		return -1, fmt.Errorf("%q matches several %ss (%s) — use the id", q, k.noun, strings.Join(labels, ", "))
	}
	return k.index(items, q)
}

func selectedProject(st routing.State, ref string, names projectNames, list func() projectsView) (routing.Project, error) {
	for _, t := range st.Projects {
		if t.ProjectID == ref || t.EnrollmentID == ref {
			return t, nil
		}
	}
	if len(st.Projects) == 0 {
		return routing.Project{}, fmt.Errorf("no ticked project matches %q: none is ticked", ref)
	}
	live, candidates := list(), make([]project, 0, len(st.Projects))
	for _, t := range st.Projects {
		name := names.Projects[t.ProjectID]
		if r := live.findProject(t.OrganizationID, t.ProjectID); r != nil && r.Name != "" {
			name = r.Name
		}
		candidates = append(candidates, project{ID: t.ProjectID, Name: name})
	}
	k := matchKind[project]{noun: "ticked project", id: projectKind.id, name: projectKind.name}
	idx, err := matchUniqueRef(k, candidates, ref, func(p project) string { return fmt.Sprintf("%s (%s)", cmp.Or(p.Name, p.ID), p.ID) })
	if err != nil {
		return routing.Project{}, err
	}
	return st.Projects[idx], nil
}

func unselectedProject(v projectsView, ref string) (orgRow, projectRow, error) {
	type candidate struct {
		org     orgRow
		project projectRow
	}
	var all []candidate
	for _, o := range v.Organizations {
		for _, t := range o.Projects {
			all = append(all, candidate{o, t})
		}
	}
	k := matchKind[candidate]{noun: "project", id: func(c candidate) string { return c.project.ID }, name: func(c candidate) string { return c.project.Name }}
	idx, err := matchUniqueRef(k, all, ref, func(c candidate) string {
		return fmt.Sprintf("%s (%s)", orgProjectLabel(orgTitle(c.org), cmp.Or(c.project.Name, c.project.ID)), c.project.ID)
	})
	if err != nil {
		var inaccessible []string
		for _, o := range v.Organizations {
			if o.Inaccessible {
				inaccessible = append(inaccessible, orgTitle(o))
			}
		}
		if len(inaccessible) > 0 {
			err = fmt.Errorf("%w (inaccessible organizations not listed: %s)", err, strings.Join(inaccessible, ", "))
		}
		return orgRow{}, projectRow{}, err
	}
	o, t := all[idx].org, all[idx].project
	switch {
	case o.Inaccessible:
		return orgRow{}, projectRow{}, fmt.Errorf("you no longer have access to %s, so %s cannot be ticked", orgTitle(o), cmp.Or(t.Name, t.ID))
	case t.Selected:
		return orgRow{}, projectRow{}, fmt.Errorf("%s %s is already ticked", orgTitle(o), cmp.Or(t.Name, t.ID))
	case t.Unreadable != "":
		return orgRow{}, projectRow{}, fmt.Errorf("%s's policy could not be read (%s), so it cannot be ticked", cmp.Or(t.Name, t.ID), t.Unreadable)
	}
	return o, t, nil
}
