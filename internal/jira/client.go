// Package jira is a thin, typed client for the Jira REST API. It targets Jira
// Cloud (REST API v3, ADF, accountId identities) and Jira Server/Data Center
// (REST API v2, plain-text descriptions, username/key identities), selecting
// the dialect from the auth mode. It is intentionally dependency free (net/http
// only) and hidden behind the Client interface so it can be mocked in tests and
// swapped without touching the MCP layer.
package jira

import "context"

// User is a Jira account. On Cloud it is identified by AccountID; on
// Server/Data Center by Name (username) and Key, where AccountID is empty.
type User struct {
	AccountID   string `json:"accountId"`
	Name        string `json:"name"` // DC username
	Key         string `json:"key"`  // DC user key
	DisplayName string `json:"displayName"`
	Email       string `json:"emailAddress,omitempty"`
	Active      bool   `json:"active"`
}

// Ref returns the identifier used to reference this user when setting an issue
// field: the Cloud accountId when present, otherwise the Server/DC username.
//
// The opaque DC user Key (e.g. "JIRAUSER41400") is deliberately NOT used as a
// fallback: it is not valid in the reporter/assignee `name` field, so sending it
// would mis-reference the account or be rejected by Jira. When both AccountID and
// Name are empty Ref returns "", which callers must treat as an unusable identity
// (fail closed) rather than file a ticket under the wrong or no account.
func (u User) Ref() string {
	if u.AccountID != "" {
		return u.AccountID
	}
	return u.Name
}

// Project is a Jira project.
type Project struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

// IssueType is a project issue type.
type IssueType struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Subtask bool   `json:"subtask"`
}

// FieldMeta describes a single field on the create screen for a project +
// issue type, as returned by the createmeta endpoint.
type FieldMeta struct {
	FieldID  string `json:"fieldId"`
	Name     string `json:"name"`
	Required bool   `json:"required"`
}

// CreateMeta is the set of settable fields for a project + issue type.
type CreateMeta struct {
	Fields map[string]FieldMeta
}

// Allowed reports whether a field id can be set on the create screen.
func (m *CreateMeta) Allowed(fieldID string) bool {
	if m == nil {
		return false
	}
	_, ok := m.Fields[fieldID]
	return ok
}

// MissingRequired returns the ids of required fields that are not present in
// the provided set of fields we intend to send.
func (m *CreateMeta) MissingRequired(provided map[string]struct{}) []FieldMeta {
	if m == nil {
		return nil
	}
	var missing []FieldMeta
	for id, f := range m.Fields {
		if !f.Required {
			continue
		}
		if _, ok := provided[id]; !ok {
			missing = append(missing, f)
		}
	}
	return missing
}

// CreateIssueInput is the normalized input for creating an issue. Identity
// fields are pre-resolved by the caller to the dialect-appropriate reference
// (Cloud accountId or DC username), and the client wraps them accordingly.
type CreateIssueInput struct {
	ProjectKey  string
	IssueTypeID string
	Summary     string
	Description string // plain text; rendered to ADF on Cloud, raw on DC. Empty to omit.
	ReporterID  string // accountId (Cloud) or username (DC); empty to omit
	AssigneeID  string // accountId (Cloud) or username (DC); empty to omit
	Priority    string // priority name, empty to omit
	Labels      []string
	Components  []string // component names
	DueDate     string   // YYYY-MM-DD, empty to omit
	ParentKey   string   // empty to omit
	ExtraFields map[string]any
}

// CreatedIssue is the result of a successful create.
type CreatedIssue struct {
	ID  string `json:"id"`
	Key string `json:"key"`
	URL string `json:"-"` // browse URL, derived from base URL
}

// UpdateIssueInput is the set of fields to change on an existing issue. Only
// non-empty (for slices, non-nil) fields are sent; the rest are left unchanged.
// Identity and rich-text fields follow the active dialect, like CreateIssue.
type UpdateIssueInput struct {
	Summary     string   // empty to leave unchanged
	Description string   // empty to leave unchanged
	AssigneeID  string   // accountId (Cloud) or username (DC); empty to leave unchanged
	Priority    string   // priority name; empty to leave unchanged
	Labels      []string // nil to leave unchanged; otherwise REPLACES the labels
	Components  []string // nil to leave unchanged; otherwise REPLACES the components
	DueDate     string   // YYYY-MM-DD; empty to leave unchanged
	// Clear lists Jira field ids (e.g. "assignee", "duedate") to empty. An
	// empty value above means "leave unchanged", so clearing needs its own list.
	Clear       []string
	ExtraFields map[string]any
}

// HasChanges reports whether any field is set or cleared.
func (in UpdateIssueInput) HasChanges() bool {
	return in.Summary != "" || in.Description != "" || in.AssigneeID != "" ||
		in.Priority != "" || in.Labels != nil || in.Components != nil ||
		in.DueDate != "" || len(in.Clear) > 0 || len(in.ExtraFields) > 0
}

// Comment is a comment on an issue. Body is always plain text: the Cloud v3
// API returns an ADF tree, which the client flattens, while Server/DC returns
// the raw string. Author, Created and Updated are only populated when reading
// comments; a create/edit response fills whatever Jira echoes back.
type Comment struct {
	ID      string `json:"id"`
	Body    string `json:"body"`
	Author  string `json:"author"`  // display name
	Created string `json:"created"` // Jira timestamp, as returned
	Updated string `json:"updated"` // Jira timestamp, as returned
	URL     string `json:"-"`       // browse URL of the parent issue
}

// Issue is a read view of an existing issue. Description is plain text, like
// Comment.Body: the Cloud ADF tree is flattened, the Server/DC string is kept.
// People are reported by display name.
type Issue struct {
	Key         string   `json:"key"`
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	Status      string   `json:"status"`
	IssueType   string   `json:"issueType"`
	Priority    string   `json:"priority,omitempty"`
	Assignee    string   `json:"assignee,omitempty"`
	Reporter    string   `json:"reporter,omitempty"`
	Labels      []string `json:"labels"`
	Components  []string `json:"components"`
	DueDate     string   `json:"dueDate,omitempty"`
	Parent      string   `json:"parent,omitempty"` // parent issue key
	Created     string   `json:"created"`          // Jira timestamp, as returned
	Updated     string   `json:"updated"`          // Jira timestamp, as returned
	URL         string   `json:"url"`
}

// SearchPage is one page of issue search results. NextStartAt is the offset
// of the next page, or 0 when this is the last page. Total is the number of
// issues Jira matched for the whole query, across all pages.
type SearchPage struct {
	Issues      []Issue
	NextStartAt int
	Total       int
}

// Transition is an available workflow transition for an issue.
type Transition struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	ToName string `json:"toStatus"` // name of the status this transition moves to
}

// ServiceDesk is the Jira Service Management desk behind a project. Its ID is
// the desk's own id, which need not equal the customer portal's id.
type ServiceDesk struct {
	ID          string `json:"id"`
	ProjectID   string `json:"projectId"`
	ProjectKey  string `json:"projectKey"`
	ProjectName string `json:"projectName"`
}

// RequestType is a Jira Service Management request type: one form on the
// customer portal. IssueTypeID is empty where Jira does not report it (some
// Data Center versions leave it out).
type RequestType struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	IssueTypeID string `json:"issueTypeId,omitempty"`
}

// FieldSchema is Jira's description of a field's type, e.g. type "option"
// with custom "...:select" for a single select list.
type FieldSchema struct {
	Type   string `json:"type"`
	Items  string `json:"items,omitempty"`
	System string `json:"system,omitempty"`
	Custom string `json:"custom,omitempty"`
}

// FieldValue is one allowed value of a field. Children are the second-level
// values of a cascading select.
type FieldValue struct {
	Value    string       `json:"value"`
	Label    string       `json:"label"`
	Children []FieldValue `json:"children,omitempty"`
}

// RequestTypeField is one field on a request type's form.
type RequestTypeField struct {
	FieldID     string       `json:"fieldId"`
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Required    bool         `json:"required"`
	Schema      FieldSchema  `json:"jiraSchema"`
	ValidValues []FieldValue `json:"validValues,omitempty"`
}

// RequestTypeForm is a request type's form as the caller sees it.
// CanRaiseOnBehalfOf tells whether the caller may raise the request for
// someone else, which needs the caller to be an agent on the desk.
type RequestTypeForm struct {
	CanRaiseOnBehalfOf bool               `json:"canRaiseOnBehalfOf"`
	Fields             []RequestTypeField `json:"requestTypeFields"`
}

// CreateRequestInput is the normalized input for raising a customer request
// through a service desk. The desk applies the request type's own routing:
// issue type, components and hidden fields come from its configuration.
type CreateRequestInput struct {
	ServiceDeskID string
	RequestTypeID string
	Summary       string
	Description   string // plain text; empty to omit
	// OnBehalfOf is the accountId (Cloud) or username (DC) of the person the
	// request is raised for; empty raises it as the calling account.
	OnBehalfOf string
	// Fields are the other form fields, keyed by field id, with values in
	// Jira's field input format (e.g. {"id": "10112"} for a select list).
	Fields map[string]any
}

// CreatedRequest is the result of raising a customer request. URL is the
// request's customer portal page when Jira reports one, else its issue page.
type CreatedRequest struct {
	IssueID  string `json:"issueId"`
	IssueKey string `json:"issueKey"`
	URL      string `json:"url"`
}

// Client is the subset of Jira used by the server.
type Client interface {
	// Myself returns the authenticated account; used as a credential check.
	Myself(ctx context.Context) (*User, error)
	// SearchUsers finds users by name/email query (Cloud user search).
	SearchUsers(ctx context.Context, query string) ([]User, error)
	// SearchProjects lists projects, optionally filtered by query.
	SearchProjects(ctx context.Context, query string) ([]Project, error)
	// IssueTypes returns the issue types valid for a project.
	IssueTypes(ctx context.Context, projectKey string) ([]IssueType, error)
	// CreateMeta returns the settable fields for a project + issue type.
	CreateMeta(ctx context.Context, projectKey, issueTypeID string) (*CreateMeta, error)
	// CreateIssue creates an issue and returns its key/id.
	CreateIssue(ctx context.Context, in CreateIssueInput) (*CreatedIssue, error)
	// IssueKey returns the current key of an issue. Jira resolves the old key
	// of a moved issue to the issue in its new project, so this is the key
	// whose project actually holds the issue.
	IssueKey(ctx context.Context, key string) (string, error)
	// GetIssue reads the main fields of an existing issue.
	GetIssue(ctx context.Context, key string) (*Issue, error)
	// SearchIssues runs a JQL query and returns up to limit issues starting
	// at offset startAt. The description is filled in only when
	// withDescription is set; labels, due date and parent never are.
	SearchIssues(ctx context.Context, jql string, startAt, limit int, withDescription bool) (*SearchPage, error)
	// UpdateIssue edits fields on an existing issue.
	UpdateIssue(ctx context.Context, key string, in UpdateIssueInput) error
	// AddComment appends a comment to an existing issue.
	AddComment(ctx context.Context, key, body string) (*Comment, error)
	// ListComments returns the most recent comments on an issue, oldest first,
	// capped at limit.
	ListComments(ctx context.Context, key string, limit int) ([]Comment, error)
	// UpdateComment replaces the body of an existing comment.
	UpdateComment(ctx context.Context, key, commentID, body string) (*Comment, error)
	// Transitions lists the workflow transitions currently available for an issue.
	Transitions(ctx context.Context, key string) ([]Transition, error)
	// TransitionIssue applies a transition, optionally with a comment.
	TransitionIssue(ctx context.Context, key, transitionID, comment string) error
	// ServiceDeskFor returns the service desk of a project, or nil when the
	// project is not a service desk or Jira Service Management is not
	// installed.
	ServiceDeskFor(ctx context.Context, projectKey string) (*ServiceDesk, error)
	// RequestTypes lists the request types of a service desk that the caller
	// can see.
	RequestTypes(ctx context.Context, serviceDeskID string) ([]RequestType, error)
	// RequestTypeForm returns the fields of a request type's form.
	RequestTypeForm(ctx context.Context, serviceDeskID, requestTypeID string) (*RequestTypeForm, error)
	// CreateRequest raises a customer request on a service desk.
	CreateRequest(ctx context.Context, in CreateRequestInput) (*CreatedRequest, error)
	// BrowseURL returns the human-facing URL for an issue key.
	BrowseURL(key string) string
}
