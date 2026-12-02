package cli

type organization struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role,omitempty"`
	Type string `json:"type,omitempty"`
}

const personalType = "personal"

type listOrganizationsResponse struct {
	Organizations []organization `json:"organizations"`
}
