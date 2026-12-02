package cli

type organization struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role,omitempty"`
	Type string `json:"type,omitempty"`
}

func (o organization) note() string {
	if o.Type == "personal" {
		return "personal"
	}
	return o.Role
}

type listOrganizationsResponse struct {
	Organizations []organization `json:"organizations"`
}
