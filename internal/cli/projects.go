package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

var errServerKeyProjects = errors.New("this machine signs in with a project server key (TERMA_API_KEY), which stays on its one project: sign in as yourself with `terma setup` to see your project")

func (app *App) newProjectsCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "projects",
		Short: "Show the project this machine sends telemetry to",
		Long: `Show your personal workspace's project, which this machine sends telemetry to, and what
its policy collects; --json prints it as JSON.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return app.runProjects(cmd, asJSON) },
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the project as JSON")
	return cmd
}

func (app *App) runProjects(cmd *cobra.Command, asJSON bool) error {
	if !app.stateReady() {
		return errTornDown
	}
	if app.flags.output != "" {
		switch format, err := app.resolveFormat(); {
		case err != nil:
			return err
		case format == output.FormatJSON:
			asJSON = true
		case format != output.FormatTable:
			return fmt.Errorf("`terma projects` supports table and json output, not %s", format)
		}
	}
	cfg, err := app.loadConfig()
	if err != nil {
		return err
	}
	if cfg.APIKey != "" || cfg.ServerKeySignIn {
		return errServerKeyProjects
	}
	st, err := loadRoutingState(app.stateDir, cfg.ProfileName)
	if err != nil {
		return err
	}
	if st.Account == sendas.NoPersonLane {
		return errServerKeyProjects
	}
	if err := verifyProjectsAccount(app.dir, cfg, st); err != nil {
		return err
	}
	v := app.listProjects(cmd.Context(), cfg, st)
	if asJSON {
		return output.Render(cmd.OutOrStdout(), output.FormatJSON, output.Table{}, v)
	}
	v.state = st
	if signIn, ok := doctor.SignIn(cfg, app.doctorProbes(cfg)); !ok {
		v.notSending = signIn
	}
	renderProjects(cmd.OutOrStdout(), v)
	return nil
}

func verifyProjectsAccount(dir string, cfg *config.Config, st routing.State) error {
	if cfg.Account != "" && cfg.Account != st.Account {
		return fmt.Errorf("%w: this profile's routing state belongs to another account — run `terma setup`", routing.ErrAccountMismatch)
	}
	if live := auth.Account(dir, cfg.ProfileName, cfg.AuthURL); auth.ValidAccountKey(live) && live != st.Account {
		return fmt.Errorf("%w: this machine is signed in as another account — run `terma setup`", routing.ErrAccountMismatch)
	}
	return nil
}

func loadRoutingState(stateDir, profile string) (routing.State, error) {
	switch st, ok, err := routing.Load(stateDir, profile); {
	case err != nil:
		return routing.State{}, fmt.Errorf("this machine's routing state cannot be read, so nothing is sent: run `terma setup` again: %w", err)
	case !ok:
		return routing.State{}, errors.New("this profile has no routing state, so nothing is sent: run `terma setup`")
	default:
		return st, nil
	}
}

func renderProjects(w io.Writer, v projectsView) {
	names := projectNames{Projects: map[string]string{}, Orgs: map[string]string{}}
	for _, o := range v.Organizations {
		names.Orgs[o.ID] = orgTitle(o)
		for _, t := range o.Projects {
			names.Projects[t.ID] = cmp.Or(t.Name, t.ID)
		}
	}
	u := newSetupUI(w, false)
	var dests []orgProject
	now := time.Now()
	for _, t := range v.state.Projects {
		if t.StateAt(now) == routing.Refused {
			continue
		}
		dests = append(dests, orgProject{cmp.Or(names.Orgs[t.OrganizationID], t.OrganizationID), cmp.Or(names.Projects[t.ProjectID], t.ProjectID), t.Personal})
	}
	switch {
	case v.notSending != "":
		u.Warn("Not sending", v.notSending)
	case len(dests) == 0:
		u.Warn("Sending to", "Nowhere. Nothing is sent.")
	default:
		u.Summary("Sending to", sendingTo(dests))
	}
	for _, o := range v.Organizations {
		for _, t := range o.Projects {
			if t.Selected {
				if label, action := projectAttention(t); label != "" {
					u.Warn(label, projectLabel(names, routing.Project{ProjectID: t.ID, OrganizationID: o.ID, Personal: o.Type == "personal"})+". "+action)
				}
			}
		}
	}
	if v.Unlisted != "" {
		u.Caution("Note", "Your organizations could not be listed.")
	}
	u.title, u.warnTitle = "All set.", "Your project needs you."
	if v.notSending != "" || len(dests) == 0 {
		u.warnTitle = "Nothing is sent from this machine."
	}
	u.headline()
	u.printLines()
}

func projectAttention(t projectRow) (label, action string) {
	switch {
	case t.Unreadable != "":
		return "Unreadable", "Its policy could not be read."
	case t.State == routing.SignInNeeded:
		return "Signed out", "Run `terma setup` to sign in again."
	case t.State == routing.Suspended, t.State == routing.Refused:
		return "Blocked", "Run `terma setup` to set it up again."
	case t.State == routing.Expired:
		return "Out of date", "Its policy could not be refreshed. Check the network."
	}
	return "", ""
}

func orgTitle(o orgRow) string { return cmp.Or(o.Name, o.ID) }
