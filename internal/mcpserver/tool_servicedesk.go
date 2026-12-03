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

// maxListedRequestTypes caps how many names an unknown-request-type error
// lists, so a large desk does not flood the caller.
const maxListedRequestTypes = 10

// resolveRequestType picks the request type ref names: an exact id, or else
// a name compared without case. Like user resolution it fails closed: no
// match or several matches is an error, never a guess.
func resolveRequestType(types []jira.RequestType, ref, project string) (*jira.RequestType, error) {
	ref = strings.TrimSpace(ref)
	for i := range types {
		if types[i].ID == ref {
			return &types[i], nil
		}
	}
	var matches []*jira.RequestType
	for i := range types {
		if strings.EqualFold(types[i].Name, ref) {
			matches = append(matches, &types[i])
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		names := make([]string, 0, maxListedRequestTypes)
		for i := 0; i < len(types) && i < maxListedRequestTypes; i++ {
			names = append(names, types[i].Name)
		}
		more := ""
		if len(types) > maxListedRequestTypes {
			more = fmt.Sprintf(" and %d more; see list_request_types", len(types)-maxListedRequestTypes)
		}
		return nil, fmt.Errorf("request type %q not found in %s; request types: %s%s",
			ref, project, strings.Join(names, ", "), more)
	default:
		ids := make([]string, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, m.ID)
		}
		return nil, fmt.Errorf("request type name %q matches %d request types in %s (ids %s); pass the id",
			ref, len(matches), project, strings.Join(ids, ", "))
	}
}

func listRequestTypeFieldsTool() mcp.Tool {
	return mcp.NewTool("list_request_type_fields",
		mcp.WithDescription("List the fields of a Jira Service Management request type's form: id, name, whether it is required, its Jira type and, for choice fields, the allowed values (each value is the option id to send as {\"id\": value} in create_service_request; label is display text only). Also tells whether create_service_request may raise it on behalf of someone else here, which needs both this server's on-behalf rule and Jira's permission."),
		mcp.WithString("project", mcp.Required(), mcp.Description("Project key of a service desk the caller may use.")),
		mcp.WithString("request_type", mcp.Required(), mcp.Description("Request type id or exact name, from list_request_types.")),
	)
}

func (s *Server) handleListRequestTypeFields(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	project, err := req.RequireString("project")
	if err != nil {
		return mcp.NewToolResultError("project is required"), nil
	}
	ref, err := req.RequireString("request_type")
	if err != nil {
		return mcp.NewToolResultError("request_type is required"), nil
	}
	desk, err := s.requireServiceDesk(ctx, project)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	p := s.principal(ctx)
	client := p.client
	// The request type must be one of this desk's, so a caller cannot read a
	// form of a desk outside the policy by passing its request type id.
	types, err := client.RequestTypes(ctx, desk.ID)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	rt, err := resolveRequestType(types, ref, desk.ProjectKey)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	form, err := client.RequestTypeForm(ctx, desk.ID, rt.ID)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	required := 0
	for _, f := range form.Fields {
		if f.Required {
			required++
		}
	}
	return mcp.NewToolResultStructured(map[string]any{
		"project":     desk.ProjectKey,
		"requestType": rt,
		// Jira answers for the account the client acts as, which in the
		// shared-account modes is the service account, not the caller.
		"canRaiseOnBehalfOf": form.CanRaiseOnBehalfOf && p.onBehalf,
		"fields":             form.Fields,
	}, fmt.Sprintf("%s in %s has %d field(s), %d required",
		rt.Name, desk.ProjectKey, len(form.Fields), required)), nil
}
