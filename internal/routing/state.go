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
	StateID           string `json:"state_id,omitempty"`
	Generation        int64  `json:"generation"`
	ConsentGeneration int64  `json:"consent_generation,omitempty"`
	Profile           string `json:"profile"`
	Account           string `json:"account"`
	Teams             []Team `json:"teams"`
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
		slices.EqualFunc(a.Teams, b.Teams, func(x, y Team) bool { return x.EnrollmentID == y.EnrollmentID })
}

type Team struct {
	EnrollmentID   string        `json:"enrollment_id"`
	OrganizationID string        `json:"organization_id"`
	AuthURL        string        `json:"auth_url"`
	TeamID         string        `json:"team_id"`
	Personal       bool          `json:"personal,omitempty"`
	Epoch          int64         `json:"epoch"`
	Policy         config.Policy `json:"policy"`
	Refusals       int           `json:"refusals,omitempty"`
	RefusedAt      time.Time     `json:"refused_at,omitzero"`
	SignInNeeded   bool          `json:"sign_in_needed,omitempty"`
	LastError      ErrorClass    `json:"last_error,omitempty"`
	Contradicted   string        `json:"default_contradiction,omitempty"`
}

type TeamState string

const (
	Active       TeamState = "active"
	Expired      TeamState = "expired"
	SignInNeeded TeamState = "sign_in_needed"
	Suspended    TeamState = "suspended"
	Refused      TeamState = "refused"
	Contradicted TeamState = "default_contradiction"
)

func (t Team) StateAt(now time.Time) TeamState {
	switch {
	case t.Contradicted != "":
		return Contradicted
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

func (t Team) refused() bool { return t.Refusals >= 2 }

func (t Team) owns(p config.Policy) bool {
	return t.TeamID != "" && t.OrganizationID != "" && t.AuthURL != "" &&
		p.TeamID == t.TeamID && p.OrganizationID == t.OrganizationID && p.AuthURL == t.AuthURL
}

func (t Team) collectsEverything() bool {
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

func sanitizeTeamPolicy(pol config.Policy, personal bool) config.Policy {
	if pol.Global() && !personal {
		pol.Mode, pol.Repositories = config.ModeRepo, nil
	}
	return pol
}

func (s *State) ApplyRefresh(r Refresh) (bool, error) {
	t := s.team(r.EnrollmentID)
	if t == nil || r.Epoch != t.Epoch {
		return false, nil
	}
	wasRefused := t.Refusals >= 2
	switch {
	case r.Policy != nil:
		if !t.owns(*r.Policy) || r.Policy.Revision < t.Policy.Revision {
			return false, errors.New("the refreshed policy is another project's, organization's or environment's, or an older revision")
		}
		if err := s.ObserveDefault(t.TeamID, nil, r.Policy.Default, r.Policy.DefaultKnown); err != nil {
			return true, err
		}
		pol := sanitizeTeamPolicy(*r.Policy, t.Personal)
		if !pol.DefaultKnown {
			pol.Default, pol.DefaultKnown = t.Policy.Default, t.Policy.DefaultKnown
		}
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
	for i := range s.Teams {
		t := &s.Teams[i]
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

func (t *Team) markOrgAccessLost(ts time.Time) {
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

func (s *State) team(id string) *Team {
	for i := range s.Teams {
		if s.Teams[i].EnrollmentID == id {
			return &s.Teams[i]
		}
	}
	return nil
}

func (s State) Team(id string) (Team, bool) {
	t := s.team(id)
	if t == nil {
		return Team{}, false
	}
	cp := *t
	cp.Policy.Repositories = slices.Clone(t.Policy.Repositories)
	return cp, true
}

func (s *State) Select(t Team) (string, error) {
	if t.Policy.FetchedAt.IsZero() || t.OrganizationID == "" || !t.owns(t.Policy) {
		return "", errors.New("a project is selected only with its organization and its own validated policy")
	}
	if t.Policy.Global() && !t.Personal {
		return "", errors.New("only the default project's policy may collect everything")
	}
	for _, have := range s.Teams {
		if have.TeamID == t.TeamID {
			return "", fmt.Errorf("project %s is already selected", t.TeamID)
		}
		if t.Personal && have.Personal {
			return "", errors.New("only one personal project can be selected")
		}
	}
	id, err := NewEnrollmentID()
	if err != nil {
		return "", err
	}
	t.EnrollmentID, t.Epoch, t.Refusals, t.RefusedAt, t.SignInNeeded, t.LastError = id, 0, 0, time.Time{}, false, ""
	if t.Personal || len(s.Teams) == 0 || !s.Teams[len(s.Teams)-1].Personal {
		s.Teams = append(s.Teams, t)
	} else {
		s.Teams = append(s.Teams[:len(s.Teams)-1:len(s.Teams)-1], t, s.Teams[len(s.Teams)-1])
	}
	return id, nil
}

var ErrNoDefault = errors.New("your default project must stay selected")

func (s State) PersonLane() bool { return s.Account != sendas.NoPersonLane }

func (s State) CheckSelection() error {
	if !s.PersonLane() {
		return nil
	}
	n := 0
	for _, t := range s.Teams {
		if t.Personal {
			n++
		}
	}
	if n != 1 || !s.Teams[len(s.Teams)-1].Personal {
		return ErrNoDefault
	}
	return nil
}

var ErrDefaultContradiction = errors.New("the server and this machine disagree about your default project, so nothing was changed and sessions for it are held: contact Terma support")

func (t Team) confirmedDefault() bool { return t.Policy.Default && t.Policy.DefaultKnown }

const (
	causeList = "list"
	causeSelf = "self"
)

func (s *State) ObserveDefault(teamID string, listed *bool, policy, known bool) error {
	if !s.PersonLane() {
		return nil
	}
	at := slices.IndexFunc(s.Teams, func(t Team) bool { return t.TeamID == teamID })
	var why []string
	mark := func(i int, cause string) {
		if i >= 0 {
			s.Teams[i].Contradicted = cause
		}
	}
	if listed != nil && known && *listed != policy {
		why = append(why, fmt.Sprintf("the project list and the policy of project %s disagree about whether it is your default project", teamID))
		mark(at, causeList)
	}
	if known && at >= 0 && s.Teams[at].Policy.DefaultKnown && s.Teams[at].Policy.Default != policy {
		why = append(why, fmt.Sprintf("the server now reports that project %s %s your default project", teamID, map[bool]string{true: "is", false: "is not"}[policy]))
		mark(at, causeSelf)
	}
	if known && policy {
		for i, t := range s.Teams {
			if i != at && t.confirmedDefault() {
				why = append(why, fmt.Sprintf("the server names project %s as your default project, but %s already is", teamID, t.TeamID))
				mark(i, teamID)
				mark(at, causeSelf)
			}
		}
	}
	switch {
	case len(why) > 0:
		return fmt.Errorf("%w: %s", ErrDefaultContradiction, strings.Join(why, "; "))
	case !known:
		return nil
	}
	if at >= 0 && (s.Teams[at].Contradicted == causeSelf || s.Teams[at].Contradicted == causeList && listed != nil) {
		s.Teams[at].Contradicted = ""
	}
	for i := range s.Teams {
		if s.Teams[i].Contradicted == teamID {
			s.Teams[i].Contradicted = ""
		}
	}
	return nil
}

func (s *State) EnsureDefault(personalOrg, authURL string, t Team) (string, bool, error) {
	switch {
	case !s.PersonLane():
		return "", false, errors.New("a server key's state has no default project")
	case !t.Personal || personalOrg == "" || authURL == "" || t.OrganizationID != personalOrg || t.AuthURL != authURL:
		return "", false, errors.New("the default project must be the signed-in account's own, in its personal workspace and environment")
	case t.Policy.FetchedAt.IsZero() || !t.owns(t.Policy):
		return "", false, errors.New("the default project is selected only with its own validated policy")
	case !t.Policy.Default:
		return "", false, ErrDefaultContradiction
	}
	if cur, ok := s.Default(); ok {
		if cur.TeamID != t.TeamID || cur.OrganizationID != personalOrg {
			return "", false, ErrDefaultContradiction
		}
		return cur.EnrollmentID, false, nil
	}
	at := -1
	for i, have := range s.Teams {
		switch {
		case have.AuthURL != authURL:
			return "", false, fmt.Errorf("project %s is in another environment than the default project", have.TeamID)
		case have.TeamID == t.TeamID && (have.OrganizationID != personalOrg || have.Policy.DefaultKnown && !have.Policy.Default):
			return "", false, ErrDefaultContradiction
		case have.TeamID == t.TeamID:
			at = i
		case have.confirmedDefault():
			return "", false, ErrDefaultContradiction
		}
	}
	for i := range s.Teams {
		if i != at && s.Teams[i].Personal {
			s.Teams[i].Personal = false
			s.Teams[i].Policy = sanitizeTeamPolicy(s.Teams[i].Policy, false)
		}
	}
	if at < 0 {
		id, err := s.Select(t)
		return id, err == nil, err
	}
	have := s.Teams[at]
	have.Personal = true
	if t.Policy.Revision > have.Policy.Revision {
		have.Policy = t.Policy
	} else if t.Policy.Revision == have.Policy.Revision {
		have.Policy.Mode, have.Policy.Repositories = t.Policy.Mode, t.Policy.Repositories
	}
	have.Policy.Default, have.Policy.DefaultKnown = true, true
	have.Refusals, have.RefusedAt, have.LastError, have.Contradicted = 0, time.Time{}, "", ""
	have.Epoch++
	s.Teams = append(slices.Delete(slices.Clone(s.Teams), at, at+1), have)
	return have.EnrollmentID, true, nil
}

func (s *State) Deselect(enrollmentID string) bool {
	for i, t := range s.Teams {
		if t.EnrollmentID == enrollmentID {
			s.Teams = append(s.Teams[:i:i], s.Teams[i+1:]...)
			return true
		}
	}
	return false
}

func (s State) Selected(enrollmentID string) bool {
	return s.team(enrollmentID) != nil
}

func (s State) check() error {
	if !ValidAccount(s.Account) {
		return fmt.Errorf("invalid account %q in routing state", s.Account)
	}
	seen := map[string]bool{}
	for i, t := range s.Teams {
		switch {
		case t.EnrollmentID == "" || seen[t.EnrollmentID]:
			return fmt.Errorf("project %d has a missing or repeated enrollment", i)
		case t.Personal && i != len(s.Teams)-1:
			return errors.New("the personal project must be last")
		case t.Policy.Global() && !t.Personal:
			return fmt.Errorf("project %s collects everything but is not personal", t.TeamID)
		case !t.owns(t.Policy):
			return fmt.Errorf("project %s holds a policy fetched for another project, organization or environment", t.TeamID)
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
