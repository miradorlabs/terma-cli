package routing

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const accountKeyLen = 16

func ValidAccount(a string) bool {
	if a == sendas.NoPersonLane {
		return true
	}
	return len(a) == accountKeyLen && strings.Trim(a, "0123456789abcdef") == ""
}

type State struct {
	StateID           string      `json:"state_id,omitempty"`
	Generation        int64       `json:"generation"`
	ConsentGeneration int64       `json:"consent_generation,omitempty"`
	Profile           string      `json:"profile"`
	Account           string      `json:"account"`
	Projects          []Project   `json:"projects"`
	Departed          []Departure `json:"departed,omitempty"`
}

type Departure struct {
	Account        string `json:"account"`
	EnrollmentID   string `json:"enrollment_id"`
	OrganizationID string `json:"organization_id"`
	AuthURL        string `json:"auth_url"`
	ProjectID      string `json:"project_id"`
	Personal       bool   `json:"personal,omitempty"`
	Epoch          int64  `json:"epoch"`
	Revision       int64  `json:"revision"`
}

func (s State) departuresTo(account string) []Departure {
	departed := slices.Clone(s.Departed)
	if account == s.Account {
		return departed
	}
	for _, t := range s.Projects {
		departed = append(departed, Departure{
			Account: s.Account, EnrollmentID: t.EnrollmentID, OrganizationID: t.OrganizationID,
			AuthURL: t.AuthURL, ProjectID: t.ProjectID, Personal: t.Personal, Epoch: t.Epoch, Revision: t.Policy.Revision,
		})
	}
	return departed
}

func (s State) enrollmentFor(t Project) (id string, epoch int64, err error) {
	for _, d := range s.Departed {
		if d.Account == s.Account && d.OrganizationID == t.OrganizationID && d.AuthURL == t.AuthURL &&
			d.ProjectID == t.ProjectID && d.Personal == t.Personal {
			if t.Policy.Revision < d.Revision {
				return "", 0, errors.New("the project's policy is an older revision than the one this account last had")
			}
			return d.EnrollmentID, d.Epoch + 1, nil
		}
	}
	id, err = NewEnrollmentID()
	return id, 0, err
}

func (s State) Expect() Expect {
	g := s.Generation
	return Expect{Account: s.Account, StateID: s.StateID, Generation: &g}
}

func (s State) ExpectConsent() Expect {
	g := s.ConsentGeneration
	return Expect{Account: s.Account, StateID: s.StateID, ConsentGeneration: &g}
}

func SameGeneration(a, b State) bool {
	return a.StateID == b.StateID && a.Generation == b.Generation && a.Account == b.Account &&
		slices.EqualFunc(a.Projects, b.Projects, func(x, y Project) bool { return x.EnrollmentID == y.EnrollmentID })
}

type Project struct {
	EnrollmentID   string        `json:"enrollment_id"`
	OrganizationID string        `json:"organization_id"`
	AuthURL        string        `json:"auth_url"`
	ProjectID      string        `json:"project_id"`
	Personal       bool          `json:"personal,omitempty"`
	Epoch          int64         `json:"epoch"`
	Policy         config.Policy `json:"policy"`
	Refusals       int           `json:"refusals,omitempty"`
	RefusedAt      time.Time     `json:"refused_at,omitzero"`
	SignInNeeded   bool          `json:"sign_in_needed,omitempty"`
	LastError      ErrorClass    `json:"last_error,omitempty"`
}

type ProjectState string

const (
	Active       ProjectState = "active"
	Expired      ProjectState = "expired"
	SignInNeeded ProjectState = "sign_in_needed"
	Suspended    ProjectState = "suspended"
	Refused      ProjectState = "refused"
)

func (t Project) StateAt(now time.Time) ProjectState {
	switch {
	case t.Refusals >= 2:
		return Refused
	case t.SignInNeeded:
		return SignInNeeded
	case t.Refusals == 1:
		return Suspended
	case t.Policy.FetchedAt.IsZero() || t.Policy.Expired(now):
		return Expired
	}
	return Active
}

func (t Project) refused() bool { return t.Refusals >= 2 }

func (t Project) owns(p config.Policy) bool {
	return t.ProjectID != "" && t.OrganizationID != "" && t.AuthURL != "" &&
		p.ProjectID == t.ProjectID && p.OrganizationID == t.OrganizationID && p.AuthURL == t.AuthURL
}

func (t Project) collectsEverything() bool {
	return t.Personal && t.Policy.Global()
}

type ErrorClass string

const (
	Transient     ErrorClass = "transient"
	SignIn        ErrorClass = "sign_in"
	Terminal      ErrorClass = "terminal"
	OrgAccessLost ErrorClass = "org_access_lost"
)

type Refresh struct {
	EnrollmentID string
	Epoch        int64
	Policy       *config.Policy
	Failure      ErrorClass
	At           time.Time
}

func sanitizeProjectPolicy(pol config.Policy, personal bool) config.Policy {
	if pol.Global() && !personal {
		pol.Mode, pol.Repositories = config.ModeRepo, nil
	}
	return pol
}

func (s *State) ApplyRefresh(r Refresh) (bool, error) {
	t := s.project(r.EnrollmentID)
	if t == nil || r.Epoch != t.Epoch {
		return false, nil
	}
	wasRefused := t.Refusals >= 2
	switch {
	case r.Policy != nil:
		if !t.owns(*r.Policy) || r.Policy.Revision < t.Policy.Revision {
			return false, errors.New("the refreshed policy is another project's, organization's or environment's, or an older revision")
		}
		pol := sanitizeProjectPolicy(*r.Policy, t.Personal)
		t.Policy, t.Refusals, t.RefusedAt, t.SignInNeeded, t.LastError = pol, 0, time.Time{}, false, ""
		t.Epoch++
	case r.Failure == Terminal:
		t.Refusals++
		t.Epoch++
		t.LastError = Terminal
		if !wasRefused && t.Refusals >= 2 {
			t.RefusedAt = refusedTimestamp(r.At)
		}
	case r.Failure == OrgAccessLost:
		t.markOrgAccessLost(refusedTimestamp(r.At))
	case r.Failure == SignIn:
		t.SignInNeeded, t.LastError = true, SignIn
		t.Epoch++
	case r.Failure == Transient:
		t.LastError = Transient
	default:
		return false, fmt.Errorf("refresh for %s carries neither a policy nor a failure", r.EnrollmentID)
	}
	return true, nil
}

func (s *State) ApplyOrgAccessLost(organizationID, authURL string, epochs map[string]int64, at time.Time) bool {
	if organizationID == "" || authURL == "" || len(epochs) == 0 {
		return false
	}
	var changed bool
	ts := refusedTimestamp(at)
	for i := range s.Projects {
		t := &s.Projects[i]
		if t.OrganizationID != organizationID || t.AuthURL != authURL {
			continue
		}
		wantEpoch, ok := epochs[t.EnrollmentID]
		if !ok || t.Epoch != wantEpoch {
			continue
		}
		t.markOrgAccessLost(ts)
		changed = true
	}
	return changed
}

func (t *Project) markOrgAccessLost(ts time.Time) {
	wasRefused := t.Refusals >= 2
	if t.Refusals < 2 {
		t.Refusals = 2
	}
	t.Epoch++
	t.LastError = OrgAccessLost
	if !wasRefused {
		t.RefusedAt = ts
	}
}

func refusedTimestamp(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now().UTC()
	}
	return at.UTC()
}

func (s *State) project(id string) *Project {
	for i := range s.Projects {
		if s.Projects[i].EnrollmentID == id {
			return &s.Projects[i]
		}
	}
	return nil
}

func (s State) Project(id string) (Project, bool) {
	t := s.project(id)
	if t == nil {
		return Project{}, false
	}
	cp := *t
	cp.Policy.Repositories = slices.Clone(t.Policy.Repositories)
	return cp, true
}

func (s *State) Select(t Project) (string, error) {
	if t.Policy.FetchedAt.IsZero() || t.OrganizationID == "" || !t.owns(t.Policy) {
		return "", errors.New("a project is selected only with its organization and its own validated policy")
	}
	if t.Policy.Global() && !t.Personal {
		return "", errors.New("only a personal organization's policy may collect everything")
	}
	for _, have := range s.Projects {
		if have.ProjectID == t.ProjectID {
			return "", fmt.Errorf("project %s is already selected", t.ProjectID)
		}
		if t.Personal && have.Personal {
			return "", errors.New("only one personal project can be selected")
		}
	}
	id, epoch, err := s.enrollmentFor(t)
	if err != nil {
		return "", err
	}
	t.EnrollmentID, t.Epoch, t.Refusals, t.RefusedAt, t.SignInNeeded, t.LastError = id, epoch, 0, time.Time{}, false, ""
	if t.Personal || len(s.Projects) == 0 || !s.Projects[len(s.Projects)-1].Personal {
		s.Projects = append(s.Projects, t)
	} else {
		s.Projects = append(s.Projects[:len(s.Projects)-1:len(s.Projects)-1], t, s.Projects[len(s.Projects)-1])
	}
	return id, nil
}

func (s *State) Deselect(enrollmentID string) bool {
	for i, t := range s.Projects {
		if t.EnrollmentID == enrollmentID {
			s.Projects = append(s.Projects[:i:i], s.Projects[i+1:]...)
			return true
		}
	}
	return false
}

func (s State) Selected(enrollmentID string) bool {
	return s.project(enrollmentID) != nil
}

func (s State) check() error {
	if !ValidAccount(s.Account) {
		return fmt.Errorf("invalid account %q in routing state", s.Account)
	}
	seen := map[string]bool{}
	for i, t := range s.Projects {
		switch {
		case t.EnrollmentID == "" || seen[t.EnrollmentID]:
			return fmt.Errorf("project %d has a missing or repeated enrollment", i)
		case t.Personal && i != len(s.Projects)-1:
			return errors.New("the user profile must be last")
		case t.Policy.Global() && !t.Personal:
			return fmt.Errorf("project %s collects everything but is not a user profile", t.ProjectID)
		case !t.owns(t.Policy):
			return fmt.Errorf("project %s holds a policy fetched for another project, organization or environment", t.ProjectID)
		}
		seen[t.EnrollmentID] = true
	}
	return nil
}

func NewEnrollmentID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
