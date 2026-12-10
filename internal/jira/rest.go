package jira

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RESTClient is the net/http-backed implementation of Client. It speaks both
// dialects: Jira Cloud (REST API v3, ADF, accountId) under basic
// auth, and Jira Server/Data Center (REST API v2, plain-text, username/key)
// under bearer-PAT auth. The dialect is selected by authMode at construction.
type RESTClient struct {
	baseURL    string
	authHeader string
	dc         bool // Data Center / Server dialect (REST v2) vs Cloud (v3)
	ver        string
	http       *http.Client
}

// NewRESTClient builds a client. authMode is "cloud" (basic email:token, REST v3) or
// "dc" (bearer PAT, REST v2).
func NewRESTClient(baseURL, authMode, email, apiToken, pat string, timeout time.Duration) *RESTClient {
	dc := authMode == "dc"
	var authHeader string
	if dc {
		authHeader = "Bearer " + pat
	} else {
		creds := base64.StdEncoding.EncodeToString([]byte(email + ":" + apiToken))
		authHeader = "Basic " + creds
	}
	return newRESTClient(baseURL, dc, authHeader, timeout)
}

// NewCallerClient builds a client with no credentials of its own, for a server
// that acts with each caller's Jira credentials. Derive a client per caller
// with WithAuthorization; the unauthenticated base only serves ServerInfo.
func NewCallerClient(baseURL, authMode string, timeout time.Duration) *RESTClient {
	return newRESTClient(baseURL, authMode == "dc", "", timeout)
}

func newRESTClient(baseURL string, dc bool, authHeader string, timeout time.Duration) *RESTClient {
	ver := "3"
	if dc {
		ver = "2"
	}
	return &RESTClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		authHeader: authHeader,
		dc:         dc,
		ver:        ver,
		http: &http.Client{
			Timeout: timeout,
			// Do not follow redirects: a 302 to an HTML login/XSRF page would
			// otherwise be returned as a 200 HTML body and fail JSON decoding with
			// a confusing error. Surfacing the redirect as a non-2xx is clearer.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// WithAuthorization returns a client that sends the given Authorization header
// value (e.g. "Bearer <PAT>") instead of its own. It shares the HTTP client,
// and so the connection pool, with c.
func (c *RESTClient) WithAuthorization(header string) Client {
	cp := *c
	cp.authHeader = header
	return &cp
}

// ServerInfo checks that Jira answers. It needs no credentials, so it works
// for a server that holds none of its own.
func (c *RESTClient) ServerInfo(ctx context.Context) error {
	_, err := c.do(ctx, "get server info", http.MethodGet, c.api("/serverInfo"), nil, nil)
	return err
}

// api builds a REST path for the active API version, e.g. "/rest/api/2/myself".
func (c *RESTClient) api(suffix string) string {
	return "/rest/api/" + c.ver + suffix
}

// browseURL builds the human-facing URL for an issue key.
func (c *RESTClient) browseURL(key string) string {
	return c.baseURL + "/browse/" + key
}

// BrowseURL implements Client.
func (c *RESTClient) BrowseURL(key string) string { return c.browseURL(key) }

// userRef wraps a resolved user identifier in the dialect-appropriate object
// for an issue field: {"name": ...} for DC/Server, {"accountId": ...} for Cloud.
func (c *RESTClient) userRef(id string) map[string]any {
	if c.dc {
		return map[string]any{"name": id}
	}
	return map[string]any{"accountId": id}
}

// renderText returns the dialect-appropriate representation of a rich-text body:
// a plain string (wiki markup) on Server/DC REST v2, an ADF document on Cloud
// REST v3.
func (c *RESTClient) renderText(text string) any {
	if c.dc {
		return text
	}
	return TextToADF(text)
}

// componentRefs wraps component names in the {"name": ...} objects Jira expects.
func componentRefs(names []string) []any {
	refs := make([]any, 0, len(names))
	for _, name := range names {
		refs = append(refs, map[string]any{"name": name})
	}
	return refs
}

// Rate-limit retry policy. Jira answers 429 before it processes a request, so
// retrying is safe for every method, including create. Other 5xx answers are
// not retried: a create may already have taken effect.
const (
	maxRateLimitRetries = 2
	maxRetryWait        = 10 * time.Second
)

// do executes a request and returns the response body for 2xx, or an *APIError.
// A 429 is retried up to maxRateLimitRetries times, waiting as long as
// Retry-After asks; when Jira asks for more than maxRetryWait the 429 is
// returned at once instead of holding the tool call.
func (c *RESTClient) do(ctx context.Context, op, method, path string, query url.Values, body any) ([]byte, error) {
	full := c.baseURL + path
	if len(query) > 0 {
		full += "?" + query.Encode()
	}

	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("%s: marshaling request: %w", op, err)
		}
		payload = b
	}

	for attempt := 0; ; attempt++ {
		data, apiErr, err := c.send(ctx, op, method, full, payload)
		if err != nil {
			return nil, err
		}
		if apiErr == nil {
			return data, nil
		}
		if apiErr.StatusCode != http.StatusTooManyRequests || attempt == maxRateLimitRetries {
			return nil, apiErr
		}
		wait := time.Duration(apiErr.RetryAfter) * time.Second
		if apiErr.RetryAfter < 0 {
			wait = time.Second << attempt // no usable Retry-After: 1s, 2s
		}
		if wait > maxRetryWait {
			return nil, apiErr
		}
		select {
		case <-ctx.Done():
			return nil, apiErr
		case <-time.After(wait):
		}
	}
}

// send performs one HTTP round trip. It returns the body for 2xx, an *APIError
// for a non-2xx answer, or a plain error when no answer was read.
func (c *RESTClient) send(ctx context.Context, op, method, full string, payload []byte) ([]byte, *APIError, error) {
	var reqBody io.Reader
	if payload != nil {
		reqBody = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, full, reqBody)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: building request: %w", op, err)
	}
	if c.authHeader != "" {
		req.Header.Set("Authorization", c.authHeader)
	}
	req.Header.Set("Accept", "application/json")
	// Bypass Jira's XSRF check; Server/DC rejects mutating REST calls without it,
	// returning an HTML page instead of JSON. Harmless on Cloud and for GETs.
	req.Header.Set("X-Atlassian-Token", "no-check")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// Some Service Management versions refuse parts of servicedeskapi with
	// 412 unless the caller opts into experimental endpoints; the header is
	// harmless where it is not needed.
	if strings.HasPrefix(full, c.baseURL+serviceDeskAPI+"/") {
		req.Header.Set("X-ExperimentalApi", "opt-in")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _ = resp.Body.Close() }()

	// Cap the response body to avoid unbounded memory use.
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: reading response: %w", op, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		return nil, parseAPIError(op, resp.StatusCode, retryAfter, data), nil
	}
	return data, nil, nil
}

// parseRetryAfter reads a Retry-After header, which is either a number of
// seconds or an HTTP date. It returns the wait in whole seconds (rounded up),
// or -1 when the header is absent or unusable.
func parseRetryAfter(v string, now time.Time) int {
	v = strings.TrimSpace(v)
	if v == "" {
		return -1
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs < 0 {
			return -1
		}
		return secs
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return -1
	}
	d := at.Sub(now)
	if d <= 0 {
		return 0
	}
	return int((d + time.Second - 1) / time.Second)
}

// Myself implements Client.
func (c *RESTClient) Myself(ctx context.Context) (*User, error) {
	data, err := c.do(ctx, "get current user", http.MethodGet, c.api("/myself"), nil, nil)
	if err != nil {
		return nil, err
	}
	var u User
	if err := json.Unmarshal(data, &u); err != nil {
		return nil, fmt.Errorf("decoding myself: %w", err)
	}
	return &u, nil
}

// SearchUsers implements Client. Cloud uses the `query` parameter; Data Center
// uses `username` and matches against username/display-name/email.
func (c *RESTClient) SearchUsers(ctx context.Context, query string) ([]User, error) {
	q := url.Values{}
	if c.dc {
		q.Set("username", query)
	} else {
		q.Set("query", query)
	}
	q.Set("maxResults", "50")
	data, err := c.do(ctx, "search users", http.MethodGet, c.api("/user/search"), q, nil)
	if err != nil {
		return nil, err
	}
	var users []User
	if err := json.Unmarshal(data, &users); err != nil {
		return nil, fmt.Errorf("decoding user search: %w", err)
	}
	return users, nil
}

// SearchProjects implements Client. Cloud has a paginated /project/search with
// server-side filtering; Data Center returns the full /project array, which we
// filter client-side to honor the query.
func (c *RESTClient) SearchProjects(ctx context.Context, query string) ([]Project, error) {
	if c.dc {
		data, err := c.do(ctx, "search projects", http.MethodGet, c.api("/project"), nil, nil)
		if err != nil {
			return nil, err
		}
		var all []Project
		if err := json.Unmarshal(data, &all); err != nil {
			return nil, fmt.Errorf("decoding project list: %w", err)
		}
		return filterProjects(all, query), nil
	}

	q := url.Values{}
	if query != "" {
		q.Set("query", query)
	}
	q.Set("maxResults", "50")
	data, err := c.do(ctx, "search projects", http.MethodGet, c.api("/project/search"), q, nil)
	if err != nil {
		return nil, err
	}
	var page struct {
		Values []Project `json:"values"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		return nil, fmt.Errorf("decoding project search: %w", err)
	}
	return page.Values, nil
}

// filterProjects keeps projects whose key or name contains query (case
// insensitive). An empty query keeps everything.
func filterProjects(in []Project, query string) []Project {
	query = strings.TrimSpace(strings.ToLower(query))
	if query == "" {
		return in
	}
	out := make([]Project, 0, len(in))
	for _, p := range in {
		if strings.Contains(strings.ToLower(p.Key), query) || strings.Contains(strings.ToLower(p.Name), query) {
			out = append(out, p)
		}
	}
	return out
}

// IssueTypes implements Client. On Data Center the issue types come straight
// from the project resource (the createmeta endpoint is unreliable across DC
// versions); on Cloud they come from the dedicated createmeta/issuetypes path.
func (c *RESTClient) IssueTypes(ctx context.Context, projectKey string) ([]IssueType, error) {
	if c.dc {
		data, err := c.do(ctx, "list issue types", http.MethodGet,
			c.api("/project/"+url.PathEscape(projectKey)), nil, nil)
		if err != nil {
			return nil, err
		}
		var proj struct {
			IssueTypes []IssueType `json:"issueTypes"`
		}
		if err := json.Unmarshal(data, &proj); err != nil {
			return nil, fmt.Errorf("decoding project issue types: %w", err)
		}
		return proj.IssueTypes, nil
	}

	// Different Jira versions key the array as "issueTypes" or "values".
	path := c.api("/issue/createmeta/" + url.PathEscape(projectKey) + "/issuetypes")
	return createMetaPages[IssueType](ctx, c, "list issue types", path, "issueTypes", "values")
}

// createMetaPageSize is the page size asked of the Cloud createmeta paths.
const createMetaPageSize = 50

// createMetaPages reads every page of a Cloud createmeta list. The paths are
// paged by startAt/maxResults with a total; a large form spills past the
// first page, and reading only that page would miss fields. Jira versions
// name the array differently, so arrayKeys lists the names to try. A page
// without a total is taken as the only one.
func createMetaPages[T any](ctx context.Context, c *RESTClient, op, path string, arrayKeys ...string) ([]T, error) {
	var all []T
	for startAt := 0; ; {
		q := url.Values{}
		q.Set("startAt", strconv.Itoa(startAt))
		q.Set("maxResults", strconv.Itoa(createMetaPageSize))
		data, err := c.do(ctx, op, http.MethodGet, path, q, nil)
		if err != nil {
			return nil, err
		}
		var page map[string]json.RawMessage
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, fmt.Errorf("%s: decoding response: %w", op, err)
		}
		var items []T
		for _, key := range arrayKeys {
			if raw, ok := page[key]; ok {
				if err := json.Unmarshal(raw, &items); err != nil {
					return nil, fmt.Errorf("%s: decoding %s: %w", op, key, err)
				}
				if len(items) > 0 {
					break
				}
			}
		}
		all = append(all, items...)
		var total int
		raw, hasTotal := page["total"]
		if hasTotal {
			if err := json.Unmarshal(raw, &total); err != nil {
				return nil, fmt.Errorf("%s: decoding total: %w", op, err)
			}
		}
		if len(items) == 0 || !hasTotal || startAt+len(items) >= total {
			return all, nil
		}
		startAt += len(items)
	}
}

// CreateMeta implements Client. The returned metadata is used for best-effort
// pre-validation; callers skip validation when this returns an error.
//
// On Jira Server/Data Center this deliberately FAILS OPEN: DC createmeta is
// unreliable (frequently restricted or disabled — verified broken on the target
// instance), and more importantly the reporter on-behalf-of flow must never be
// blocked by a metadata pre-check when the service account holds Modify
// Reporter. So DC always returns an error here, which callers treat as "skip
// pre-validation" and rely on Jira's own create-time validation instead.
func (c *RESTClient) CreateMeta(ctx context.Context, projectKey, issueTypeID string) (*CreateMeta, error) {
	if c.dc {
		return nil, fmt.Errorf("createmeta pre-validation is skipped on Jira Server/Data Center")
	}

	path := c.api("/issue/createmeta/" + url.PathEscape(projectKey) +
		"/issuetypes/" + url.PathEscape(issueTypeID))
	fields, err := createMetaPages[FieldMeta](ctx, c, "get create metadata", path, "fields", "values")
	if err != nil {
		return nil, err
	}
	meta := &CreateMeta{Fields: make(map[string]FieldMeta, len(fields))}
	for _, f := range fields {
		meta.Fields[f.FieldID] = f
	}
	return meta, nil
}

// CreateIssue implements Client.
func (c *RESTClient) CreateIssue(ctx context.Context, in CreateIssueInput) (*CreatedIssue, error) {
	fields := map[string]any{}
	// Team-supplied extra fields (custom fields) are applied FIRST so the core
	// fields below always win. Combined with config-load validation that rejects
	// reserved keys, this prevents a mapping's `fields` from overriding routing
	// or identity (e.g. project/issuetype/reporter).
	for k, v := range in.ExtraFields {
		fields[k] = v
	}
	fields["project"] = map[string]any{"key": in.ProjectKey}
	fields["issuetype"] = map[string]any{"id": in.IssueTypeID}
	fields["summary"] = in.Summary
	if in.Description != "" {
		fields["description"] = c.renderText(in.Description)
	}
	if in.ReporterID != "" {
		fields["reporter"] = c.userRef(in.ReporterID)
	}
	if in.AssigneeID != "" {
		fields["assignee"] = c.userRef(in.AssigneeID)
	}
	if in.Priority != "" {
		fields["priority"] = map[string]any{"name": in.Priority}
	}
	if len(in.Labels) > 0 {
		fields["labels"] = in.Labels
	}
	if len(in.Components) > 0 {
		fields["components"] = componentRefs(in.Components)
	}
	if in.DueDate != "" {
		fields["duedate"] = in.DueDate
	}
	if in.ParentKey != "" {
		fields["parent"] = map[string]any{"key": in.ParentKey}
	}

	data, err := c.do(ctx, "create issue", http.MethodPost, c.api("/issue"), nil, map[string]any{"fields": fields})
	if err != nil {
		return nil, err
	}
	var out CreatedIssue
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("decoding create response: %w", err)
	}
	out.URL = c.browseURL(out.Key)
	return &out, nil
}

// issueFields is the field list GetIssue requests, so Jira does not send every
// custom field on the issue.
const issueFields = "summary,description,status,issuetype,priority,assignee,reporter," +
	"labels,components,duedate,parent,created,updated"

// named is the {"name": ...} shape Jira uses for status, priority, etc.
type named struct {
	Name string `json:"name"`
}

// person is the part of a Jira user object GetIssue reports.
type person struct {
	DisplayName string `json:"displayName"`
}

// wireIssue is an issue as Jira returns it, for the fields in issueFields.
type wireIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Status      named           `json:"status"`
		IssueType   named           `json:"issuetype"`
		Priority    named           `json:"priority"`
		Assignee    person          `json:"assignee"`
		Reporter    person          `json:"reporter"`
		Labels      []string        `json:"labels"`
		Components  []named         `json:"components"`
		DueDate     string          `json:"duedate"`
		Parent      struct {
			Key string `json:"key"`
		} `json:"parent"`
		Created string `json:"created"`
		Updated string `json:"updated"`
	} `json:"fields"`
}

// toIssue converts a decoded wire issue into the exported form. Optional
// fields Jira returns as null (assignee, priority, parent) or did not send
// decode to empty values.
func (c *RESTClient) toIssue(w wireIssue) Issue {
	f := w.Fields
	components := make([]string, 0, len(f.Components))
	for _, comp := range f.Components {
		components = append(components, comp.Name)
	}
	labels := f.Labels
	if labels == nil {
		labels = []string{}
	}
	return Issue{
		Key:         w.Key,
		Summary:     f.Summary,
		Description: decodeRichText(f.Description),
		Status:      f.Status.Name,
		IssueType:   f.IssueType.Name,
		Priority:    f.Priority.Name,
		Assignee:    f.Assignee.DisplayName,
		Reporter:    f.Reporter.DisplayName,
		Labels:      labels,
		Components:  components,
		DueDate:     f.DueDate,
		Parent:      f.Parent.Key,
		Created:     f.Created,
		Updated:     f.Updated,
		URL:         c.browseURL(w.Key),
	}
}

// GetIssue implements Client.
func (c *RESTClient) GetIssue(ctx context.Context, key string) (*Issue, error) {
	q := url.Values{}
	q.Set("fields", issueFields)
	data, err := c.do(ctx, "get issue", http.MethodGet, c.api("/issue/"+url.PathEscape(key)), q, nil)
	if err != nil {
		return nil, err
	}
	var w wireIssue
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("decoding issue: %w", err)
	}
	issue := c.toIssue(w)
	return &issue, nil
}

// searchFields is the field list SearchIssues requests: enough to pick an
// issue from a result list. The description is costly per hit, so it is added
// only when the caller asks for it.
var searchFields = []string{"summary", "status", "issuetype", "priority", "assignee", "reporter",
	"components", "created", "updated"}

// SearchIssues implements Client. Only Server/Data Center is supported: Cloud
// replaced /rest/api/3/search with an endpoint that pages differently, and
// is not wired up yet. POST keeps long JQL out of the URL.
//
// validateQuery is off so a value that does not exist (a project, issue key
// or version) matches nothing instead of failing with "does not exist". The
// caller is scoped to some projects, and that error would tell them whether
// a key exists in a project they may not use. Syntax errors still fail.
func (c *RESTClient) SearchIssues(ctx context.Context, jql string, startAt, limit int, withDescription bool) (*SearchPage, error) {
	if !c.dc {
		return nil, errors.New("issue search is only supported on Jira Server/Data Center")
	}
	fields := searchFields
	if withDescription {
		fields = append(slices.Clone(searchFields), "description")
	}
	data, err := c.do(ctx, "search issues", http.MethodPost, c.api("/search"), nil, map[string]any{
		"jql":           jql,
		"startAt":       startAt,
		"maxResults":    limit,
		"fields":        fields,
		"validateQuery": false,
	})
	if err != nil {
		return nil, err
	}
	var w struct {
		StartAt int         `json:"startAt"`
		Total   int         `json:"total"`
		Issues  []wireIssue `json:"issues"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("decoding search results: %w", err)
	}
	page := &SearchPage{Issues: make([]Issue, 0, len(w.Issues)), Total: w.Total}
	for _, wi := range w.Issues {
		page.Issues = append(page.Issues, c.toIssue(wi))
	}
	if next := w.StartAt + len(w.Issues); len(w.Issues) > 0 && next < w.Total {
		page.NextStartAt = next
	}
	return page, nil
}

// IssueKey implements Client. Only the summary field is requested, to keep the
// response small; the key is always part of the issue resource.
func (c *RESTClient) IssueKey(ctx context.Context, key string) (string, error) {
	q := url.Values{}
	q.Set("fields", "summary")
	data, err := c.do(ctx, "get issue key", http.MethodGet, c.api("/issue/"+url.PathEscape(key)), q, nil)
	if err != nil {
		return "", err
	}
	var w struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(data, &w); err != nil {
		return "", fmt.Errorf("decoding issue key: %w", err)
	}
	if w.Key == "" {
		return "", fmt.Errorf("get issue key: Jira returned no key for %s", key)
	}
	return w.Key, nil
}

// UpdateIssue implements Client.
func (c *RESTClient) UpdateIssue(ctx context.Context, key string, in UpdateIssueInput) error {
	fields := map[string]any{}
	for k, v := range in.ExtraFields {
		fields[k] = v
	}
	if in.Summary != "" {
		fields["summary"] = in.Summary
	}
	if in.Description != "" {
		fields["description"] = c.renderText(in.Description)
	}
	if in.AssigneeID != "" {
		fields["assignee"] = c.userRef(in.AssigneeID)
	}
	if in.Priority != "" {
		fields["priority"] = map[string]any{"name": in.Priority}
	}
	if in.Labels != nil {
		fields["labels"] = in.Labels
	}
	if in.Components != nil {
		fields["components"] = componentRefs(in.Components)
	}
	if in.DueDate != "" {
		fields["duedate"] = in.DueDate
	}
	// Jira empties a field that is set to null.
	for _, id := range in.Clear {
		fields[id] = nil
	}
	// PUT returns 204 No Content on success; we only care about the error.
	_, err := c.do(ctx, "update issue", http.MethodPut,
		c.api("/issue/"+url.PathEscape(key)), nil, map[string]any{"fields": fields})
	return err
}

// wireComment is the on-the-wire shape of a Jira comment. Body is deferred
// because the dialects disagree on its type: a JSON string on Server/DC, an ADF
// object on Cloud.
type wireComment struct {
	ID     string          `json:"id"`
	Body   json.RawMessage `json:"body"`
	Author struct {
		DisplayName string `json:"displayName"`
	} `json:"author"`
	Created string `json:"created"`
	Updated string `json:"updated"`
}

// toComment converts a decoded wire comment into the exported form, flattening
// a Cloud ADF body to plain text.
func (c *RESTClient) toComment(w wireComment, key string) Comment {
	return Comment{
		ID:      w.ID,
		Body:    decodeRichText(w.Body),
		Author:  w.Author.DisplayName,
		Created: w.Created,
		Updated: w.Updated,
		URL:     c.browseURL(key),
	}
}

// decodeRichText renders a raw rich-text field (comment body, description) as
// plain text, accepting either dialect's representation. An unrecognized shape
// or JSON null yields an empty string rather than an error: an issue or comment
// we cannot render is still worth returning.
func decodeRichText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	return ADFToText(doc)
}

// AddComment implements Client.
func (c *RESTClient) AddComment(ctx context.Context, key, body string) (*Comment, error) {
	data, err := c.do(ctx, "add comment", http.MethodPost,
		c.api("/issue/"+url.PathEscape(key)+"/comment"), nil,
		map[string]any{"body": c.renderText(body)})
	if err != nil {
		return nil, err
	}
	var w wireComment
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("decoding comment response: %w", err)
	}
	out := c.toComment(w, key)
	return &out, nil
}

// ListComments implements Client. Jira paginates comments oldest first, so the
// newest ones are the LAST page: the count is read first and the window is
// requested by offset. That costs one extra cheap request but is deterministic
// on both dialects, unlike `orderBy`, which Server/DC does not honor reliably.
func (c *RESTClient) ListComments(ctx context.Context, key string, limit int) ([]Comment, error) {
	if limit <= 0 {
		limit = 20
	}
	path := c.api("/issue/" + url.PathEscape(key) + "/comment")

	count := url.Values{}
	count.Set("maxResults", "0")
	data, err := c.do(ctx, "list comments", http.MethodGet, path, count, nil)
	if err != nil {
		return nil, err
	}
	var head struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, fmt.Errorf("decoding comment count: %w", err)
	}
	if head.Total == 0 {
		return nil, nil
	}

	start := head.Total - limit
	if start < 0 {
		start = 0
	}
	q := url.Values{}
	q.Set("startAt", strconv.Itoa(start))
	q.Set("maxResults", strconv.Itoa(limit))
	data, err = c.do(ctx, "list comments", http.MethodGet, path, q, nil)
	if err != nil {
		return nil, err
	}
	var page struct {
		Comments []wireComment `json:"comments"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		return nil, fmt.Errorf("decoding comments: %w", err)
	}
	out := make([]Comment, 0, len(page.Comments))
	for _, w := range page.Comments {
		out = append(out, c.toComment(w, key))
	}
	return out, nil
}

// UpdateComment implements Client. The body is REPLACED, not appended to.
func (c *RESTClient) UpdateComment(ctx context.Context, key, commentID, body string) (*Comment, error) {
	data, err := c.do(ctx, "update comment", http.MethodPut,
		c.api("/issue/"+url.PathEscape(key)+"/comment/"+url.PathEscape(commentID)), nil,
		map[string]any{"body": c.renderText(body)})
	if err != nil {
		return nil, err
	}
	var w wireComment
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("decoding comment response: %w", err)
	}
	out := c.toComment(w, key)
	return &out, nil
}

// Transitions implements Client.
func (c *RESTClient) Transitions(ctx context.Context, key string) ([]Transition, error) {
	data, err := c.do(ctx, "list transitions", http.MethodGet,
		c.api("/issue/"+url.PathEscape(key)+"/transitions"), nil, nil)
	if err != nil {
		return nil, err
	}
	var page struct {
		Transitions []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			To   struct {
				Name string `json:"name"`
			} `json:"to"`
		} `json:"transitions"`
	}
	if err := json.Unmarshal(data, &page); err != nil {
		return nil, fmt.Errorf("decoding transitions: %w", err)
	}
	out := make([]Transition, 0, len(page.Transitions))
	for _, t := range page.Transitions {
		out = append(out, Transition{ID: t.ID, Name: t.Name, ToName: t.To.Name})
	}
	return out, nil
}

// TransitionIssue implements Client.
func (c *RESTClient) TransitionIssue(ctx context.Context, key, transitionID, comment string) error {
	payload := map[string]any{"transition": map[string]any{"id": transitionID}}
	if comment != "" {
		payload["update"] = map[string]any{
			"comment": []any{
				map[string]any{"add": map[string]any{"body": c.renderText(comment)}},
			},
		}
	}
	_, err := c.do(ctx, "transition issue", http.MethodPost,
		c.api("/issue/"+url.PathEscape(key)+"/transitions"), nil, payload)
	return err
}
