package cli

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

type setupUI struct {
	out              io.Writer
	detail           io.Writer
	p                style.Palette
	warned           bool
	lines, labels    []string
	next             []string
	title, warnTitle string
}

func newSetupUI(out io.Writer, verbose bool) *setupUI {
	detail := io.Discard
	if verbose {
		detail = out
	}
	return &setupUI{out: out, detail: detail, p: style.For(out), title: "Setup complete"}
}

const stepLabelWidth = 13

func (u *setupUI) OK(label, what string) { u.line(u.detail, u.p.OK("✓"), label, what) }

func (u *setupUI) Summary(label, what string) { u.keep(u.p.OK("✓"), label, what) }

func (u *setupUI) Warn(label, what string) {
	u.warned = true
	u.keep(u.p.Warn("!"), label, what)
}

func (u *setupUI) Caution(label, what string) { u.keep(u.p.Warn("!"), label, what) }

func (u *setupUI) keep(mark, label, what string) {
	const indent = 2 + 1 + 1 + stepLabelWidth + 1
	lines := wrapStep(what, style.Columns(u.out)-indent)
	u.lines = append(u.lines, fmt.Sprintf("  %s %-*s %s", mark, stepLabelWidth, label, u.p.Commands(lines[0])))
	u.labels = append(u.labels, label)
	for _, l := range lines[1:] {
		u.lines = append(u.lines, strings.Repeat(" ", indent)+u.p.Commands(l))
		u.labels = append(u.labels, label)
	}
}

func (u *setupUI) drop(label string) {
	var lines, labels []string
	for i, l := range u.lines {
		if u.labels[i] != label {
			lines, labels = append(lines, l), append(labels, u.labels[i])
		}
	}
	u.lines, u.labels = lines, labels
}

func (u *setupUI) Detail() io.Writer { return u.detail }

func (u *setupUI) line(out io.Writer, mark, label, what string) {
	fmt.Fprintf(out, "  %s %-*s %s\n", mark, stepLabelWidth, label, u.p.Commands(what))
}

func (u *setupUI) Then(step string) {
	if !slices.Contains(u.next, step) {
		u.next = append(u.next, step)
	}
}

func (u *setupUI) policyFetched(project string, pol config.Policy) {
	if project != "" {
		u.Summary("Project", project)
	}
	u.policyNextSteps(pol, !pol.AdmitsNone(), doctor.GitHooksOff(pol, time.Now()))
}

func (u *setupUI) projectsConfigured(orgs []organization, st routing.State, names projectNames) {
	if len(orgs) > 1 {
		u.Summary("Organizations", strings.Join(orgNamesList(orgs), ", "))
	}
	dests := make([]orgProject, 0, len(st.Projects))
	anyAdmits, gitHooksOff := false, false
	now := time.Now()
	for _, t := range st.Projects {
		dests = append(dests, orgProject{cmp.Or(names.Orgs[t.OrganizationID], t.OrganizationID), cmp.Or(names.Projects[t.ProjectID], t.ProjectID), t.Personal})
		if pol := t.Policy; !pol.AdmitsNone() {
			anyAdmits = true
			gitHooksOff = gitHooksOff || doctor.GitHooksOff(pol, now)
		}
	}
	u.Summary("Sending to", sendingTo(dests))
	u.policyNextSteps(st.Projects[0].Policy, anyAdmits, gitHooksOff)
}

func (u *setupUI) policyNextSteps(pol config.Policy, admits, gitHooksOff bool) {
	switch {
	case !admits:
		u.Warn("Collects", doctor.PolicySummary(pol))
		u.Then(doctor.NothingCollectedStep(pol))
	case gitHooksOff:
		u.Then(doctor.GitHooksOffStep)
	}
}

func (u *setupUI) reportConflicts(st routing.State, names projectNames) {
	if line := conflictLine(st, names); line != "" {
		u.Caution("Conflict", line)
	}
}

const doctorStep = "Run `terma doctor` to check everything and see which project collects each repository."

const conflictStep = "Run `terma doctor` to see which project collects each repository."

func conflictLine(st routing.State, names projectNames) string {
	var ids, labels []string
	for _, o := range routing.Overlaps(st) {
		for _, t := range []routing.Project{o.Winner, o.Other} {
			if slices.Contains(ids, t.EnrollmentID) {
				continue
			}
			ids = append(ids, t.EnrollmentID)
			if l := "'" + projectLabel(names, t) + "'"; !slices.Contains(labels, l) {
				labels = append(labels, l)
			}
		}
	}
	switch {
	case len(ids) == 0:
		return ""
	case len(labels) == 1 && len(ids) == 2:
		return "Two projects named " + labels[0] + " list the same repository."
	case len(labels) == 1:
		return fmt.Sprintf("%d projects named %s list the same repositories.", len(ids), labels[0])
	case len(labels) == 2:
		return labels[0] + " and " + labels[1] + " list the same repository."
	}
	return strings.Join(labels[:len(labels)-1], ", ") + " and " + labels[len(labels)-1] + " list the same repositories."
}

func orgNamesList(orgs []organization) []string {
	out := make([]string, 0, len(orgs))
	for _, o := range orgs {
		name := cmp.Or(o.Name, o.ID)
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func (u *setupUI) printLines() {
	if len(u.lines) > 0 {
		fmt.Fprintln(u.out)
		for _, l := range u.lines {
			fmt.Fprintln(u.out, l)
		}
	}
	u.lines, u.labels = nil, nil
}

func (u *setupUI) headline() {
	if u.warned {
		fmt.Fprintf(u.out, "\n%s\n", u.p.Warn(u.p.Bold("! "+cmp.Or(u.warnTitle, u.title+". Some steps need you."))))
	} else {
		fmt.Fprintf(u.out, "\n%s\n", u.p.OK(u.p.Bold("✓ "+u.title)))
	}
}

func (u *setupUI) finish() {
	u.headline()
	u.printLines()
	if len(u.next) == 0 {
		return
	}
	fmt.Fprintf(u.out, "\n%s\n", u.p.Bold("Next steps:"))
	width := style.Columns(u.out) - 4
	for _, step := range u.next {
		lines := wrapStep(step, width)
		fmt.Fprintf(u.out, "  %s %s\n", u.p.Brand("•"), u.p.Commands(lines[0]))
		for _, l := range lines[1:] {
			fmt.Fprintf(u.out, "    %s\n", u.p.Commands(l))
		}
	}
}

func wrapStep(step string, width int) []string {
	var out []string
	for para := range strings.SplitSeq(step, "\n") {
		out = append(out, style.Wrap(para, width)...)
	}
	return out
}

func (app *App) setupHeaderInfo(cfg *config.Config, p style.Palette) []string {
	info := []string{p.Bold("Terma CLI") + " " + p.Dim("("+app.version+")")}

	switch {
	case cfg.APIKey != "":
		info = append(info, p.Dim("using TERMA_API_KEY"))
	default:
		cred, err := auth.LoadIdentity(app.dir, cfg.ProfileName)
		if err != nil {
			info = append(info, p.Dim("not signed in — setup will sign you in"))
			break
		}
		who := cmp.Or(cred.UserEmail, "signed in")
		org := cmp.Or(cfg.OrganizationName, cfg.OrganizationID)
		if org != "" {
			who += "  " + p.Dim("("+org+")")
		}
		info = append(info, who)
	}

	if cwd, err := os.Getwd(); err == nil {
		info = append(info, p.Dim(output.TildePath(cwd)))
	}
	return info
}
