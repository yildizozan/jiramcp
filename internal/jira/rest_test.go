package jira

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// capture records the last request a test server received.
type capture struct {
	method string
	path   string
	rawQ   string
	auth   string
	xsrf   string
	exp    string
	body   map[string]any
}

func newServer(t *testing.T, status int, respBody string, cap *capture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap.method = r.Method
		cap.path = r.URL.Path
		cap.rawQ = r.URL.RawQuery
		cap.auth = r.Header.Get("Authorization")
		cap.xsrf = r.Header.Get("X-Atlassian-Token")
		cap.exp = r.Header.Get("X-ExperimentalApi")
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &cap.body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, respBody)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func dcClient(url string) *RESTClient {
	return NewRESTClient(url, "dc", "", "", "pat-123", 5*time.Second)
}
func cloudClient(url string) *RESTClient {
	return NewRESTClient(url, "cloud", "svc@yildizozan.com", "tok", "", 5*time.Second)
}

// The bug the live review caught: CreateIssue must honor the API version, not
// hardcode v3. On DC it must POST to /rest/api/2/issue with a {"name": ...}
// reporter and a plain-string description.
func TestCreateIssue_DC_PathPayloadAndAuth(t *testing.T) {
	var cap capture
	srv := newServer(t, 201, `{"id":"1000","key":"DPS-7"}`, &cap)
	c := dcClient(srv.URL)

	out, err := c.CreateIssue(context.Background(), CreateIssueInput{
		ProjectKey: "DPS", IssueTypeID: "10202", Summary: "x",
		Description: "line one", ReporterID: "ozan.yildiz", AssigneeID: "jane",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if cap.path != "/rest/api/2/issue" {
		t.Fatalf("DC create must hit /rest/api/2/issue, got %q", cap.path)
	}
	if cap.auth != "Bearer pat-123" {
		t.Fatalf("expected bearer auth, got %q", cap.auth)
	}
	if cap.exp != "" {
		t.Fatalf("core API calls must not opt into experimental endpoints, got %q", cap.exp)
	}
	if cap.xsrf != "no-check" {
		t.Fatalf("mutating DC request must send X-Atlassian-Token: no-check, got %q", cap.xsrf)
	}
	fields, _ := cap.body["fields"].(map[string]any)
	if rep, _ := fields["reporter"].(map[string]any); rep["name"] != "ozan.yildiz" {
		t.Fatalf("DC reporter must be {name}, got %v", fields["reporter"])
	}
	if asg, _ := fields["assignee"].(map[string]any); asg["name"] != "jane" {
		t.Fatalf("DC assignee must be {name}, got %v", fields["assignee"])
	}
	if desc, ok := fields["description"].(string); !ok || desc != "line one" {
		t.Fatalf("DC description must be a plain string, got %T %v", fields["description"], fields["description"])
	}
	if out.Key != "DPS-7" || out.URL != srv.URL+"/browse/DPS-7" {
		t.Fatalf("unexpected result: %+v", out)
	}
}

func TestCreateIssue_Cloud_PathPayloadAndADF(t *testing.T) {
	var cap capture
	srv := newServer(t, 201, `{"id":"1","key":"PAY-1"}`, &cap)
	c := cloudClient(srv.URL)

	if _, err := c.CreateIssue(context.Background(), CreateIssueInput{
		ProjectKey: "PAY", IssueTypeID: "1", Summary: "x",
		Description: "hi", ReporterID: "acc-1",
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if cap.path != "/rest/api/3/issue" {
		t.Fatalf("Cloud create must hit /rest/api/3/issue, got %q", cap.path)
	}
	fields, _ := cap.body["fields"].(map[string]any)
	if rep, _ := fields["reporter"].(map[string]any); rep["accountId"] != "acc-1" {
		t.Fatalf("Cloud reporter must be {accountId}, got %v", fields["reporter"])
	}
	if doc, ok := fields["description"].(map[string]any); !ok || doc["type"] != "doc" {
		t.Fatalf("Cloud description must be ADF doc, got %T", fields["description"])
	}
}

func TestMyself_DC_UsesV2AndParsesName(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"name":"ozan.yildiz","key":"JIRAUSER41400","displayName":"Ozan","active":true}`, &cap)
	u, err := dcClient(srv.URL).Myself(context.Background())
	if err != nil {
		t.Fatalf("myself: %v", err)
	}
	if cap.path != "/rest/api/2/myself" {
		t.Fatalf("DC myself path: %q", cap.path)
	}
	if u.Ref() != "ozan.yildiz" {
		t.Fatalf("Ref() should be username when accountId empty, got %q", u.Ref())
	}
}

func TestUserRef(t *testing.T) {
	cases := []struct {
		name string
		u    User
		want string
	}{
		{"cloud accountId wins", User{AccountID: "acc-1", Name: "ozan.yildiz", Key: "JIRAUSER1"}, "acc-1"},
		{"dc username when accountId empty", User{Name: "ozan.yildiz", Key: "JIRAUSER41400"}, "ozan.yildiz"},
		// The opaque DC key must NOT be used as a reporter id (it is invalid in
		// the `name` field); a key-only user has no usable reference.
		{"dc key is not a fallback", User{Key: "JIRAUSER41400", DisplayName: "Ghost"}, ""},
		{"empty user", User{}, ""},
	}
	for _, tc := range cases {
		if got := tc.u.Ref(); got != tc.want {
			t.Errorf("%s: Ref()=%q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSearchUsers_DC_UsernameParam(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `[{"name":"ozan.yildiz","key":"JIRAUSER41400","active":true}]`, &cap)
	users, err := dcClient(srv.URL).SearchUsers(context.Background(), "ozan")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if cap.path != "/rest/api/2/user/search" || cap.rawQ == "" || !contains(cap.rawQ, "username=ozan") {
		t.Fatalf("DC user search must use ?username=, got path=%q q=%q", cap.path, cap.rawQ)
	}
	if len(users) != 1 || users[0].Ref() != "ozan.yildiz" {
		t.Fatalf("unexpected users: %+v", users)
	}
}

func TestIssueTypes_DC_FromProject(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"key":"DOSD","issueTypes":[{"id":"11302","name":"Service Request"}]}`, &cap)
	types, err := dcClient(srv.URL).IssueTypes(context.Background(), "DOSD")
	if err != nil {
		t.Fatalf("issuetypes: %v", err)
	}
	if cap.path != "/rest/api/2/project/DOSD" {
		t.Fatalf("DC issue types must come from /rest/api/2/project/{key}, got %q", cap.path)
	}
	if len(types) != 1 || types[0].Name != "Service Request" {
		t.Fatalf("unexpected types: %+v", types)
	}
}

func TestSearchProjects_DC_ArrayAndFilter(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `[{"id":"1","key":"DOSD","name":"DevOps Service Desk"},{"id":"2","key":"AC","name":"Agile"}]`, &cap)
	got, err := dcClient(srv.URL).SearchProjects(context.Background(), "dosd")
	if err != nil {
		t.Fatalf("projects: %v", err)
	}
	if cap.path != "/rest/api/2/project" {
		t.Fatalf("DC project list path: %q", cap.path)
	}
	if len(got) != 1 || got[0].Key != "DOSD" {
		t.Fatalf("client-side filter failed: %+v", got)
	}
}

// On DC, CreateMeta must FAIL OPEN unconditionally and WITHOUT a network call:
// it returns (nil, error) so the caller skips pre-validation and never blocks
// the reporter on a metadata pre-check.
func TestCreateMeta_DC_FailsOpenWithoutCall(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"projects":[{"issuetypes":[{"fields":{}}]}]}`, &cap)
	meta, err := dcClient(srv.URL).CreateMeta(context.Background(), "DOSD", "11302")
	if err == nil {
		t.Fatal("DC CreateMeta must return an error so the caller fails open")
	}
	if meta != nil {
		t.Fatalf("meta must be nil on DC, got %+v", meta)
	}
	if cap.path != "" {
		t.Fatalf("DC CreateMeta must not make an HTTP call, hit %q", cap.path)
	}
}

// ExtraFields (a team's custom fields) must never override core routing/identity
// fields, even if validation were bypassed.
func TestCreateIssue_ExtraFieldsCannotOverrideCore(t *testing.T) {
	var cap capture
	srv := newServer(t, 201, `{"id":"1","key":"DPS-9"}`, &cap)
	_, err := dcClient(srv.URL).CreateIssue(context.Background(), CreateIssueInput{
		ProjectKey: "DPS", IssueTypeID: "10202", Summary: "real",
		ExtraFields: map[string]any{
			"project":           map[string]any{"key": "EVIL"},
			"summary":           "hijacked",
			"customfield_10010": map[string]any{"value": "ok"},
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	fields, _ := cap.body["fields"].(map[string]any)
	if p, _ := fields["project"].(map[string]any); p["key"] != "DPS" {
		t.Fatalf("ExtraFields must not override project, got %v", fields["project"])
	}
	if fields["summary"] != "real" {
		t.Fatalf("ExtraFields must not override summary, got %v", fields["summary"])
	}
	if cf, _ := fields["customfield_10010"].(map[string]any); cf["value"] != "ok" {
		t.Fatalf("legit custom field dropped: %v", fields["customfield_10010"])
	}
}

func TestUpdateIssue_DC_PutPathAndPayload(t *testing.T) {
	var cap capture
	srv := newServer(t, 204, ``, &cap)
	err := dcClient(srv.URL).UpdateIssue(context.Background(), "DOSD-1", UpdateIssueInput{
		Summary: "new", Description: "body", AssigneeID: "jane", Labels: []string{"x"},
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if cap.method != "PUT" || cap.path != "/rest/api/2/issue/DOSD-1" {
		t.Fatalf("DC update must PUT /rest/api/2/issue/DOSD-1, got %s %s", cap.method, cap.path)
	}
	if cap.xsrf != "no-check" {
		t.Fatalf("update must send X-Atlassian-Token: no-check, got %q", cap.xsrf)
	}
	fields, _ := cap.body["fields"].(map[string]any)
	if fields["summary"] != "new" {
		t.Fatalf("summary not set: %v", fields["summary"])
	}
	if asg, _ := fields["assignee"].(map[string]any); asg["name"] != "jane" {
		t.Fatalf("DC assignee must be {name}, got %v", fields["assignee"])
	}
	if _, ok := fields["description"].(string); !ok {
		t.Fatalf("DC description must be a plain string, got %T", fields["description"])
	}
}

func TestAddComment_DialectBody(t *testing.T) {
	var cap capture
	// DC: plain string body.
	srv := newServer(t, 201, `{"id":"9001"}`, &cap)
	c, err := dcClient(srv.URL).AddComment(context.Background(), "DOSD-1", "hi there")
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if cap.path != "/rest/api/2/issue/DOSD-1/comment" || cap.method != "POST" {
		t.Fatalf("comment path: %s %s", cap.method, cap.path)
	}
	if _, ok := cap.body["body"].(string); !ok {
		t.Fatalf("DC comment body must be a string, got %T", cap.body["body"])
	}
	if c.ID != "9001" {
		t.Fatalf("comment id: %q", c.ID)
	}

	// Cloud: ADF body.
	var cap2 capture
	srv2 := newServer(t, 201, `{"id":"1"}`, &cap2)
	if _, err := cloudClient(srv2.URL).AddComment(context.Background(), "PAY-1", "hi"); err != nil {
		t.Fatalf("cloud comment: %v", err)
	}
	if doc, ok := cap2.body["body"].(map[string]any); !ok || doc["type"] != "doc" {
		t.Fatalf("Cloud comment body must be ADF, got %T", cap2.body["body"])
	}
}

func TestTransitions_ListAndApply(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"transitions":[{"id":"11","name":"Start Progress","to":{"name":"In Progress"}}]}`, &cap)
	c := dcClient(srv.URL)
	ts, err := c.Transitions(context.Background(), "DOSD-1")
	if err != nil {
		t.Fatalf("transitions: %v", err)
	}
	if cap.path != "/rest/api/2/issue/DOSD-1/transitions" {
		t.Fatalf("transitions path: %s", cap.path)
	}
	if len(ts) != 1 || ts[0].ID != "11" || ts[0].ToName != "In Progress" {
		t.Fatalf("unexpected transitions: %+v", ts)
	}

	var cap2 capture
	srv2 := newServer(t, 204, ``, &cap2)
	if err := dcClient(srv2.URL).TransitionIssue(context.Background(), "DOSD-1", "11", "moving on"); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if cap2.method != "POST" || cap2.path != "/rest/api/2/issue/DOSD-1/transitions" {
		t.Fatalf("apply path: %s %s", cap2.method, cap2.path)
	}
	if tr, _ := cap2.body["transition"].(map[string]any); tr["id"] != "11" {
		t.Fatalf("transition id not sent: %v", cap2.body["transition"])
	}
	if _, ok := cap2.body["update"]; !ok {
		t.Fatal("comment should be sent via update.comment")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// ListComments must page to the END of the comment list (newest comments are
// last) and must decode both body dialects.
func TestListComments_DC_OffsetAndPlainBody(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"total":50,"comments":[
		{"id":"9001","body":"plain text","author":{"displayName":"Ozan"},"created":"2026-09-18T10:00:00.000+0300","updated":"2026-09-18T10:00:00.000+0300"}]}`, &cap)
	c := dcClient(srv.URL)

	got, err := c.ListComments(context.Background(), "DOSD-1", 20)
	if err != nil {
		t.Fatalf("list comments: %v", err)
	}
	if cap.method != "GET" || cap.path != "/rest/api/2/issue/DOSD-1/comment" {
		t.Fatalf("DC list path: %s %s", cap.method, cap.path)
	}
	// total=50, limit=20 -> the window must start at 30, not 0.
	if cap.rawQ != "maxResults=20&startAt=30" {
		t.Fatalf("expected the last page to be requested, got query %q", cap.rawQ)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 comment, got %d", len(got))
	}
	if got[0].Body != "plain text" || got[0].Author != "Ozan" || got[0].ID != "9001" {
		t.Fatalf("unexpected comment: %+v", got[0])
	}
	if got[0].URL != srv.URL+"/browse/DOSD-1" {
		t.Fatalf("comment URL should point at the issue, got %q", got[0].URL)
	}
}

func TestListComments_Cloud_ADFBody(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"total":1,"comments":[
		{"id":"9002","body":{"type":"doc","version":1,"content":[
			{"type":"paragraph","content":[{"type":"text","text":"from cloud"}]}]},
		 "author":{"displayName":"Jane"}}]}`, &cap)

	got, err := cloudClient(srv.URL).ListComments(context.Background(), "DOSD-1", 5)
	if err != nil {
		t.Fatalf("list comments: %v", err)
	}
	if cap.path != "/rest/api/3/issue/DOSD-1/comment" {
		t.Fatalf("cloud list must use v3, got %q", cap.path)
	}
	if len(got) != 1 || got[0].Body != "from cloud" {
		t.Fatalf("ADF body not flattened: %+v", got)
	}
}

func TestListComments_Empty_SkipsSecondRequest(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"total":0,"comments":[]}`, &cap)

	got, err := dcClient(srv.URL).ListComments(context.Background(), "DOSD-1", 20)
	if err != nil {
		t.Fatalf("list comments: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected no comments, got %+v", got)
	}
	if cap.rawQ != "maxResults=0" {
		t.Fatalf("only the count request should have been sent, last query was %q", cap.rawQ)
	}
}

func TestUpdateComment_DC_PathAndPlainBody(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"id":"9001","body":"edited","author":{"displayName":"Ozan"}}`, &cap)

	got, err := dcClient(srv.URL).UpdateComment(context.Background(), "DOSD-1", "9001", "edited")
	if err != nil {
		t.Fatalf("update comment: %v", err)
	}
	if cap.method != "PUT" || cap.path != "/rest/api/2/issue/DOSD-1/comment/9001" {
		t.Fatalf("DC update path: %s %s", cap.method, cap.path)
	}
	if cap.xsrf != "no-check" {
		t.Fatalf("mutating DC request must send X-Atlassian-Token: no-check, got %q", cap.xsrf)
	}
	if cap.body["body"] != "edited" {
		t.Fatalf("DC body must be a plain string, got %#v", cap.body["body"])
	}
	if got.ID != "9001" || got.Body != "edited" {
		t.Fatalf("unexpected comment: %+v", got)
	}
}

func TestUpdateComment_Cloud_ADFBody(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"id":"9002","body":{"type":"doc","version":1,"content":[
		{"type":"paragraph","content":[{"type":"text","text":"edited"}]}]}}`, &cap)

	got, err := cloudClient(srv.URL).UpdateComment(context.Background(), "DOSD-1", "9002", "edited")
	if err != nil {
		t.Fatalf("update comment: %v", err)
	}
	if cap.path != "/rest/api/3/issue/DOSD-1/comment/9002" {
		t.Fatalf("cloud update must use v3, got %q", cap.path)
	}
	doc, ok := cap.body["body"].(map[string]any)
	if !ok || doc["type"] != "doc" {
		t.Fatalf("cloud body must be an ADF document, got %#v", cap.body["body"])
	}
	if got.Body != "edited" {
		t.Fatalf("response body not flattened: %+v", got)
	}
}

func TestUpdateComment_PermissionDeniedSurfaces(t *testing.T) {
	var cap capture
	srv := newServer(t, 403, `{"errorMessages":["You do not have permission to edit this comment."],"errors":{}}`, &cap)

	_, err := dcClient(srv.URL).UpdateComment(context.Background(), "DOSD-1", "9001", "edited")
	if err == nil {
		t.Fatal("expected an error for HTTP 403")
	}
	if !contains(err.Error(), "permission denied") || !contains(err.Error(), "update comment") {
		t.Fatalf("403 should surface as an actionable permission error, got %q", err.Error())
	}
}

// GetIssue must request only the fields it reports, and flatten the DC string
// description as-is; null optional fields decode to empty values.
func TestGetIssue_DC_PathFieldsAndNulls(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"key":"DOSD-1","fields":{
		"summary":"Broken build","description":"line one\nline two",
		"status":{"name":"Open"},"issuetype":{"name":"Bug"},"priority":null,
		"assignee":null,"reporter":{"displayName":"Ozan"},"labels":[],
		"components":[{"name":"api"}],"duedate":null,"parent":null,
		"created":"2026-10-01T10:00:00.000+0300","updated":"2026-10-02T10:00:00.000+0300"}}`, &cap)

	got, err := dcClient(srv.URL).GetIssue(context.Background(), "DOSD-1")
	if err != nil {
		t.Fatalf("get issue: %v", err)
	}
	if cap.method != "GET" || cap.path != "/rest/api/2/issue/DOSD-1" {
		t.Fatalf("DC get path: %s %s", cap.method, cap.path)
	}
	if !contains(cap.rawQ, "fields=summary%2Cdescription") {
		t.Fatalf("expected a restricted field list, got query %q", cap.rawQ)
	}
	if got.Summary != "Broken build" || got.Description != "line one\nline two" ||
		got.Status != "Open" || got.IssueType != "Bug" || got.Reporter != "Ozan" {
		t.Fatalf("unexpected issue: %+v", got)
	}
	if got.Assignee != "" || got.Priority != "" || got.Parent != "" || got.DueDate != "" {
		t.Fatalf("null fields must decode empty: %+v", got)
	}
	if len(got.Components) != 1 || got.Components[0] != "api" || got.Labels == nil {
		t.Fatalf("unexpected components/labels: %+v", got)
	}
	if got.URL != srv.URL+"/browse/DOSD-1" {
		t.Fatalf("unexpected URL %q", got.URL)
	}
}

func TestGetIssue_Cloud_ADFDescription(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"key":"PAY-7","fields":{"summary":"s",
		"description":{"type":"doc","version":1,"content":[
			{"type":"paragraph","content":[{"type":"text","text":"from cloud"}]}]},
		"status":{"name":"Done"},"issuetype":{"name":"Task"},
		"assignee":{"displayName":"Jane"},"parent":{"key":"PAY-1"},"labels":["x"]}}`, &cap)

	got, err := cloudClient(srv.URL).GetIssue(context.Background(), "PAY-7")
	if err != nil {
		t.Fatalf("get issue: %v", err)
	}
	if cap.path != "/rest/api/3/issue/PAY-7" {
		t.Fatalf("cloud get must use v3, got %q", cap.path)
	}
	if got.Description != "from cloud" || got.Assignee != "Jane" || got.Parent != "PAY-1" {
		t.Fatalf("unexpected issue: %+v", got)
	}
}

func TestIssueKey_ReturnsCurrentKey(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"id":"10001","key":"HR-7","fields":{"summary":"moved"}}`, &cap)
	c := cloudClient(srv.URL)

	key, err := c.IssueKey(context.Background(), "PAY-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if key != "HR-7" {
		t.Fatalf("key = %q, want HR-7", key)
	}
	if cap.method != http.MethodGet || cap.path != "/rest/api/3/issue/PAY-1" || cap.rawQ != "fields=summary" {
		t.Fatalf("unexpected request: %s %s?%s", cap.method, cap.path, cap.rawQ)
	}
}

func TestIssueKey_EmptyKeyIsAnError(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{}`, &cap)
	if _, err := dcClient(srv.URL).IssueKey(context.Background(), "PAY-1"); err == nil {
		t.Fatal("expected an error when Jira returns no key")
	}
}

func TestUpdateIssue_ClearSendsNull(t *testing.T) {
	var cap capture
	srv := newServer(t, 204, ``, &cap)
	err := cloudClient(srv.URL).UpdateIssue(context.Background(), "PAY-1", UpdateIssueInput{
		Clear: []string{"assignee", "duedate"},
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	fields, _ := cap.body["fields"].(map[string]any)
	for _, id := range []string{"assignee", "duedate"} {
		v, present := fields[id]
		if !present || v != nil {
			t.Fatalf("%s must be sent as null to clear it, got present=%v value=%v", id, present, v)
		}
	}
}

func TestCallerClient_NoCredentialsThenPerCallerAuth(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"name":"ozan","active":true}`, &cap)
	base := NewCallerClient(srv.URL, "dc", 5*time.Second)

	if err := base.ServerInfo(context.Background()); err != nil {
		t.Fatalf("server info: %v", err)
	}
	if cap.path != "/rest/api/2/serverInfo" || cap.auth != "" {
		t.Fatalf("server info must GET /rest/api/2/serverInfo without credentials, got %s auth=%q", cap.path, cap.auth)
	}

	caller := base.WithAuthorization("Bearer caller-pat")
	if _, err := caller.Myself(context.Background()); err != nil {
		t.Fatalf("myself: %v", err)
	}
	if cap.auth != "Bearer caller-pat" {
		t.Fatalf("caller client must send the caller's header, got %q", cap.auth)
	}
	if err := base.ServerInfo(context.Background()); err != nil || cap.auth != "" {
		t.Fatalf("deriving a caller client must not change the base client (auth=%q)", cap.auth)
	}
}

func TestSearchIssues_DC_RequestAndPaging(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"startAt":20,"maxResults":2,"total":30,"issues":[
		{"key":"PAY-1","fields":{"summary":"one","status":{"name":"Open"},"issuetype":{"name":"Bug"},"priority":null,"assignee":{"displayName":"Jane"},"reporter":{"displayName":"Ali"},"components":[{"name":"Core"}],"created":"2026-10-01T09:00:00.000+0000","updated":"2026-11-01T10:00:00.000+0000"}},
		{"key":"PAY-2","fields":{"summary":"two","status":{"name":"Done"},"issuetype":{"name":"Task"}}}]}`, &cap)
	c := dcClient(srv.URL)

	page, err := c.SearchIssues(context.Background(), `project in ("PAY") AND (status = Open)`, 20, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	if cap.method != http.MethodPost || cap.path != "/rest/api/2/search" {
		t.Fatalf("got %s %s, want POST /rest/api/2/search", cap.method, cap.path)
	}
	if cap.body["jql"] != `project in ("PAY") AND (status = Open)` || cap.body["startAt"] != float64(20) || cap.body["maxResults"] != float64(2) {
		t.Fatalf("unexpected body: %v", cap.body)
	}
	// Validation would answer "does not exist" for keys in projects the
	// caller may not use, revealing that they exist.
	if cap.body["validateQuery"] != false {
		t.Fatalf("validateQuery must be false, got %v", cap.body["validateQuery"])
	}
	fields := requestedFields(cap.body)
	for _, f := range []string{"summary", "created", "reporter", "components"} {
		if !fields[f] {
			t.Fatalf("fields must include %q, got %v", f, cap.body["fields"])
		}
	}
	// The description is costly per hit, so it is only asked for on request.
	if fields["description"] {
		t.Fatalf("fields must not include description by default, got %v", cap.body["fields"])
	}
	if len(page.Issues) != 2 || page.Issues[0].Assignee != "Jane" || page.Issues[0].Priority != "" ||
		page.Issues[1].Status != "Done" || page.Issues[0].URL != srv.URL+"/browse/PAY-1" {
		t.Fatalf("unexpected issues: %+v", page.Issues)
	}
	if is := page.Issues[0]; is.Reporter != "Ali" || is.Created != "2026-10-01T09:00:00.000+0000" ||
		len(is.Components) != 1 || is.Components[0] != "Core" {
		t.Fatalf("unexpected reporter, created or components: %+v", is)
	}
	if page.NextStartAt != 22 {
		t.Fatalf("NextStartAt = %d, want 22", page.NextStartAt)
	}
	if page.Total != 30 {
		t.Fatalf("Total = %d, want 30", page.Total)
	}
}

func TestSearchIssues_DC_WithDescription(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"startAt":0,"total":1,"issues":[
		{"key":"PAY-1","fields":{"summary":"one","description":"needs a user"}}]}`, &cap)
	page, err := dcClient(srv.URL).SearchIssues(context.Background(), "x", 0, 20, true)
	if err != nil {
		t.Fatal(err)
	}
	if !requestedFields(cap.body)["description"] {
		t.Fatalf("fields must include description when asked, got %v", cap.body["fields"])
	}
	if page.Issues[0].Description != "needs a user" {
		t.Fatalf("Description = %q, want %q", page.Issues[0].Description, "needs a user")
	}
}

// requestedFields returns the field names a search request body asked for.
func requestedFields(body map[string]any) map[string]bool {
	set := map[string]bool{}
	list, _ := body["fields"].([]any)
	for _, f := range list {
		if name, ok := f.(string); ok {
			set[name] = true
		}
	}
	return set
}

func TestSearchIssues_DC_LastPage(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{"startAt":0,"total":1,"issues":[{"key":"PAY-1","fields":{}}]}`, &cap)
	page, err := dcClient(srv.URL).SearchIssues(context.Background(), "x", 0, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	if page.NextStartAt != 0 {
		t.Fatalf("NextStartAt = %d, want 0 on the last page", page.NextStartAt)
	}
}

func TestSearchIssues_DC_JQLErrorSurfaces(t *testing.T) {
	var cap capture
	srv := newServer(t, 400, `{"errorMessages":["Error in the JQL Query: Expecting ')' before the end of the query."],"errors":{}}`, &cap)
	_, err := dcClient(srv.URL).SearchIssues(context.Background(), "status = (", 0, 20, false)
	if err == nil || !strings.Contains(err.Error(), "Error in the JQL Query") {
		t.Fatalf("expected the JQL error to be surfaced, got %v", err)
	}
}

func TestSearchIssues_CloudUnsupported(t *testing.T) {
	var cap capture
	srv := newServer(t, 200, `{}`, &cap)
	if _, err := cloudClient(srv.URL).SearchIssues(context.Background(), "x", 0, 20, false); err == nil {
		t.Fatal("expected Cloud search to be refused")
	}
	if cap.path != "" {
		t.Fatal("must not call Jira on Cloud")
	}
}

// createMetaServer answers each startAt with the matching page body and
// records the offsets asked for.
func createMetaServer(t *testing.T, path string, pages map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var starts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		start := r.URL.Query().Get("startAt")
		starts = append(starts, start)
		body, ok := pages[start]
		if !ok {
			t.Errorf("unexpected startAt %q", start)
			body = `{"total":0,"fields":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &starts
}

// A form larger than one page must be read whole, or required fields past
// the first page go unchecked.
func TestCreateMeta_Cloud_ReadsEveryPage(t *testing.T) {
	srv, starts := createMetaServer(t, "/rest/api/3/issue/createmeta/PAY/issuetypes/10001", map[string]string{
		"0": `{"startAt":0,"maxResults":2,"total":3,"fields":[
			{"fieldId":"summary","name":"Summary","required":true},
			{"fieldId":"reporter","name":"Reporter","required":true}]}`,
		"2": `{"startAt":2,"maxResults":2,"total":3,"fields":[
			{"fieldId":"customfield_1","name":"Team","required":true}]}`,
	})

	meta, err := cloudClient(srv.URL).CreateMeta(context.Background(), "PAY", "10001")
	if err != nil {
		t.Fatalf("CreateMeta: %v", err)
	}
	if len(meta.Fields) != 3 || !meta.Fields["customfield_1"].Required {
		t.Fatalf("fields = %+v", meta.Fields)
	}
	if got := strings.Join(*starts, ","); got != "0,2" {
		t.Fatalf("startAt offsets = %s, want 0,2", got)
	}
}

func TestIssueTypes_Cloud_ReadsEveryPageAndKeyName(t *testing.T) {
	srv, starts := createMetaServer(t, "/rest/api/3/issue/createmeta/PAY/issuetypes", map[string]string{
		"0": `{"startAt":0,"maxResults":1,"total":2,"issueTypes":[{"id":"1","name":"Task"}]}`,
		"1": `{"startAt":1,"maxResults":1,"total":2,"values":[{"id":"2","name":"Bug"}]}`,
	})

	types, err := cloudClient(srv.URL).IssueTypes(context.Background(), "PAY")
	if err != nil {
		t.Fatalf("IssueTypes: %v", err)
	}
	if len(types) != 2 || types[1].Name != "Bug" || len(*starts) != 2 {
		t.Fatalf("types = %+v, offsets = %v", types, *starts)
	}
}

// Without a total there is no way to tell more pages exist; the answer is
// taken as complete, as before paging was added.
func TestCreateMeta_Cloud_NoTotalIsOnePage(t *testing.T) {
	srv, starts := createMetaServer(t, "/rest/api/3/issue/createmeta/PAY/issuetypes/10001", map[string]string{
		"0": `{"values":[{"fieldId":"summary","name":"Summary","required":true}]}`,
	})

	meta, err := cloudClient(srv.URL).CreateMeta(context.Background(), "PAY", "10001")
	if err != nil || len(meta.Fields) != 1 || len(*starts) != 1 {
		t.Fatalf("meta = %+v, err = %v, offsets = %v", meta, err, *starts)
	}
}
