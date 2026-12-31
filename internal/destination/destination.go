package destination

import (
	"cmp"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const UserProfile = "your user profile"

const unnamed = "the destination saved at setup"

type Destination struct {
	Person         bool
	Organization   string
	OrganizationID string
	Project        string
	ProjectID      string
	Environment    string
}

func Saved(p *config.Profile) Destination {
	return Destination{Person: p.SendsToUserProfile(), Organization: p.OrganizationName, OrganizationID: p.OrganizationID,
		Project: p.ProjectName, ProjectID: p.Project, Environment: p.Environment}
}

func Resolved(cfg *config.Config, projectID string) Destination {
	d := Destination{
		Person:       cfg.SendsToUserProfile() && (projectID == "" || projectID == cfg.Project),
		Organization: cfg.OrganizationName, OrganizationID: cfg.OrganizationID,
		ProjectID:   projectID,
		Environment: cfg.Environment,
	}
	if projectID != "" && (projectID == cfg.Project || projectID == cfg.ProjectID && cfg.Project == "") {
		d.Project = cfg.ProjectName
	}
	return d
}

func Routed(p routing.Project, organization, project string) Destination {
	return Destination{Person: p.Personal, Organization: organization, OrganizationID: p.OrganizationID, Project: project, ProjectID: p.ProjectID}
}

func (d Destination) Name() string {
	switch {
	case d.Person:
		return UserProfile
	case d.ProjectID == "" && d.Project == "":
		return unnamed
	}
	return joinNames(d.Organization, cmp.Or(d.Project, d.ProjectID))
}

func (d Destination) Detail() string {
	if d.Person || d.ProjectID == "" {
		return d.Name()
	}
	label := "project " + d.ProjectID
	if d.Project != "" {
		label = `project "` + d.Project + `" (` + d.ProjectID[:min(len(d.ProjectID), 8)] + ")"
	}
	if org := cmp.Or(d.Organization, d.OrganizationID); org != "" {
		label += " in " + org
	}
	if d.Environment != "" && d.Environment != config.EnvProd {
		label += " (" + d.Environment + ")"
	}
	return label
}

func (d Destination) SavedAs(sending bool) string {
	switch {
	case !d.Person && d.ProjectID == "" && d.Project == "":
		return "none"
	case !sending:
		return d.Name() + " (nothing is sent now)"
	}
	return d.Name()
}

func List(all []Destination) string {
	var orgs, lines []string
	byOrg := map[string][]string{}
	person := false
	for _, d := range all {
		if d.Person {
			person = true
			continue
		}
		org := cmp.Or(d.Organization, d.OrganizationID)
		if !slices.Contains(orgs, org) {
			orgs = append(orgs, org)
		}
		byOrg[org] = append(byOrg[org], cmp.Or(d.Project, d.ProjectID))
	}
	for _, o := range orgs {
		lines = append(lines, o+" › "+strings.Join(byOrg[o], ", "))
	}
	if person {
		lines = append(lines, UserProfile)
	}
	return strings.Join(lines, "\n")
}

func Problem(c routing.ErrorClass) string {
	switch c {
	case routing.OrgAccessLost:
		return "your account no longer has access to it"
	case routing.Terminal:
		return "Terma could not find it"
	}
	return "its refreshes were refused"
}

func joinNames(org, project string) string {
	first, _, _ := strings.Cut(org, " ")
	switch {
	case org == "" || project == org || strings.HasPrefix(project, first+" "):
		return project
	case strings.HasSuffix(org, " "+project) || genericProjects[strings.ToLower(project)]:
		return org
	}
	return org + " › " + project
}

var genericProjects = map[string]bool{"default": true, "general": true, "main": true, "project": true}
