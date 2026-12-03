package cli

import (
	"context"
	"net/url"

	"github.com/miradorlabs/terma-cli/internal/account/api"
)

type project struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description,omitempty"`
	OrganizationID string `json:"organization_id"`
	CreatedAt      string `json:"created_at,omitempty"`
	IsDefault      bool   `json:"is_default"`
}

type listProjectsResponse struct {
	Projects []project `json:"projects"`
}

func fetchProjects(ctx context.Context, client *api.Client, organizationID string) ([]project, error) {
	var query url.Values
	if organizationID != "" {
		query = url.Values{"organization_id": {organizationID}}
	}
	var resp listProjectsResponse
	if err := client.AuthGet(ctx, "/v1/projects", query, &resp); err != nil {
		return nil, err
	}
	return resp.Projects, nil
}
