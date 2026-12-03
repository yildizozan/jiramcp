package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"jiramcp/internal/jira"
)

// requireServiceDesk checks project against the caller's policy and returns
// the service desk behind it. The desk is always looked up from the project,
// never taken from the caller, so a desk id cannot reach outside the policy.
func (s *Server) requireServiceDesk(ctx context.Context, project string) (*jira.ServiceDesk, error) {
	p := s.principal(ctx)
	project = strings.ToUpper(strings.TrimSpace(project))
	if !p.policy.Allowed(project) {
		return nil, fmt.Errorf("project %q %s", project, notAllowed(p.policy))
	}
	desk, err := p.client.ServiceDeskFor(ctx, project)
	if err != nil {
		return nil, err
	}
	if desk == nil {
		return nil, fmt.Errorf("project %s is not a Jira Service Management service desk, so it has no request types; use create_jira_ticket", project)
	}
	return desk, nil
}

func listRequestTypesTool() mcp.Tool {
	return mcp.NewTool("list_request_types",
		mcp.WithDescription("List the request types (customer portal forms) of a Jira Service Management project. In a service desk the request type decides which team gets the request; choose one by its name and description."),
		mcp.WithString("project", mcp.Required(), mcp.Description("Project key of a service desk the caller may use.")),
	)
}

func (s *Server) handleListRequestTypes(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	project, err := req.RequireString("project")
	if err != nil {
		return mcp.NewToolResultError("project is required"), nil
	}
	desk, err := s.requireServiceDesk(ctx, project)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	types, err := s.principal(ctx).client.RequestTypes(ctx, desk.ID)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultStructured(
		map[string]any{"project": desk.ProjectKey, "requestTypes": types},
		fmt.Sprintf("found %d request type(s) in %s", len(types), desk.ProjectKey)), nil
}
