package mcpserver

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"jiramcp/internal/jira"
)

func createServiceRequestTool() mcp.Tool {
	return mcp.NewTool("create_service_request",
		mcp.WithDescription(
			"Raise a request in a Jira Service Management project through one of its request types, as the customer portal does. "+
				"The request type decides the issue type, components and team, so they are not parameters here; use create_jira_ticket for projects that are not service desks. "+
				"See list_request_types and list_request_type_fields first."),
		mcp.WithString("project", mcp.Required(), mcp.Description("Project key of a service desk the caller may use.")),
		mcp.WithString("request_type", mcp.Required(), mcp.Description("Request type id or exact name, from list_request_types.")),
		mcp.WithString("summary", mcp.Required(), mcp.Description("Request summary/title."), mcp.MaxLength(255)),
		mcp.WithString("description", mcp.Description("Plain-text description."), mcp.MaxLength(32000)),
		mcp.WithString("on_behalf_of",
			mcp.Description("The person to raise the request for: a user id (accountId on Cloud, username on Server/DC), or an email/display name resolved to exactly one active user. "+
				"Omit to raise it as yourself when the server runs with your own Jira token; required when it runs as a shared service account.")),
		mcp.WithObject("fields",
			mcp.Description(`Other form fields, keyed by field id from list_request_type_fields, with values in Jira's field input format: `+
				`a select list {"id": "<validValues[].value>"}, a multi-select [{"id": "..."}], a date "YYYY-MM-DD", text as a string. `+
				`A choice's validValues[].value is its option id and goes in "id"; its label is display text only. `+
				`Summary and description are parameters of their own.`)),
	)
}

// requestResult is the structured output of create_service_request.
type requestResult struct {
	Key         string `json:"key"`
	ID          string `json:"id"`
	URL         string `json:"url"`
	Project     string `json:"project"`
	RequestType string `json:"requestType"`
	RaisedFor   string `json:"raisedFor"`
}

func (s *Server) handleCreateServiceRequest(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	p := s.principal(ctx)
	project, err := req.RequireString("project")
	if err != nil {
		return mcp.NewToolResultError("project is required"), nil
	}
	ref, err := req.RequireString("request_type")
	if err != nil {
		return mcp.NewToolResultError("request_type is required"), nil
	}
	summary, err := req.RequireString("summary")
	if err != nil {
		return mcp.NewToolResultError("summary is required"), nil
	}
	fields, err := fieldsArg(req)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	description := req.GetString("description", "")

	desk, err := s.requireServiceDesk(ctx, project)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	types, err := p.client.RequestTypes(ctx, desk.ID)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	rt, err := resolveRequestType(types, ref, desk.ProjectKey)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	form, err := p.client.RequestTypeForm(ctx, desk.ID, rt.ID)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if err := checkRequestFields(form, rt.Name, fields, description != ""); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	raisedFor, other, err := s.fileAs(ctx, p, "on_behalf_of", strings.TrimSpace(req.GetString("on_behalf_of", "")))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	in := jira.CreateRequestInput{
		ServiceDeskID: desk.ID,
		RequestTypeID: rt.ID,
		Summary:       summary,
		Description:   description,
		Fields:        fields,
	}
	if other {
		// Jira only lets agents of the desk raise requests for others; say so
		// before posting rather than relay a bare 403.
		if !form.CanRaiseOnBehalfOf {
			return mcp.NewToolResultError(fmt.Sprintf(
				"on_behalf_of: Jira does not let this server's account raise %s requests on behalf of others in %s",
				rt.Name, desk.ProjectKey)), nil
		}
		in.OnBehalfOf = raisedFor
	}

	created, err := p.client.CreateRequest(ctx, in)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	s.logger.Info("request created", "caller", p.auditCaller(),
		"key", created.IssueKey, "project", desk.ProjectKey, "requestType", rt.Name, "raisedFor", raisedFor)

	res := requestResult{
		Key: created.IssueKey, ID: created.IssueID, URL: created.URL,
		Project: desk.ProjectKey, RequestType: rt.Name, RaisedFor: raisedFor,
	}
	return mcp.NewToolResultStructured(res, fmt.Sprintf("Created %s (%s) in %s for %s: %s",
		created.IssueKey, rt.Name, desk.ProjectKey, raisedFor, created.URL)), nil
}

// fieldsArg reads the optional fields object.
func fieldsArg(req mcp.CallToolRequest) (map[string]any, error) {
	raw, ok := req.GetArguments()["fields"]
	if !ok || raw == nil {
		return nil, nil
	}
	fields, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("fields must be an object keyed by field id")
	}
	return fields, nil
}

// checkRequestFields holds the request to the request type's form: summary,
// a given description and every key of fields must be fields of the form
// that this tool can set, and every required field must be given. Jira still
// validates the values.
func checkRequestFields(form *jira.RequestTypeForm, requestType string, fields map[string]any, hasDescription bool) error {
	byID := make(map[string]jira.RequestTypeField, len(form.Fields))
	for _, f := range form.Fields {
		byID[f.FieldID] = f
	}
	// A request type can hide summary or description; Jira then refuses a
	// value for them, so say so here instead of relaying a bare 400.
	if _, ok := byID["summary"]; !ok {
		return fmt.Errorf("the %s form has no summary field, so this tool cannot raise it", requestType)
	}
	if _, ok := byID["description"]; hasDescription && !ok {
		return fmt.Errorf("description: the %s form has no description field; leave it out", requestType)
	}
	var unknown []string
	for id := range fields {
		f, ok := byID[id]
		switch {
		case id == "summary" || id == "description":
			return fmt.Errorf("fields: pass %s as its own parameter", id)
		case !ok:
			unknown = append(unknown, id)
		case !settable(f):
			return fmt.Errorf("fields: %s (%s) cannot be set by this tool", f.Name, id)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("fields: %s not on the %s form; see list_request_type_fields",
			strings.Join(unknown, ", "), requestType)
	}

	var missing []string
	for _, f := range form.Fields {
		if !f.Required {
			continue
		}
		given := f.FieldID == "summary" ||
			(f.FieldID == "description" && hasDescription)
		if _, ok := fields[f.FieldID]; ok {
			given = true
		}
		if !given {
			missing = append(missing, fmt.Sprintf("%s (%s)", f.Name, f.FieldID))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required field(s) for %s: %s", requestType, strings.Join(missing, ", "))
	}
	return nil
}

// settable reports whether this tool can set a form field. Attachments need
// a separate upload first and organizations a lookup this tool does not do.
func settable(f jira.RequestTypeField) bool {
	return f.Schema.System != "attachment" && !strings.HasSuffix(f.Schema.Custom, ":sd-request-groups")
}
