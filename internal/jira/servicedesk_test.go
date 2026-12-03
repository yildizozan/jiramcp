package jira

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// deskPages serves the given bodies as consecutive pages of
// /rest/servicedeskapi/servicedesk and records each request's start offset.
func deskPages(t *testing.T, pages ...string) (*httptest.Server, *[]string) {
	t.Helper()
	return pagedServer(t, "/rest/servicedeskapi/servicedesk", pages...)
}

// pagedServer serves the given bodies as consecutive pages of path and
// records each request's start offset.
func pagedServer(t *testing.T, path string, pages ...string) (*httptest.Server, *[]string) {
	t.Helper()
	var starts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got == "" {
			t.Error("request sent without Authorization")
		}
		if got := r.Header.Get("X-ExperimentalApi"); got != "opt-in" {
			t.Errorf("X-ExperimentalApi = %q, want opt-in", got)
		}
		starts = append(starts, r.URL.Query().Get("start"))
		w.Header().Set("Content-Type", "application/json")
		i := len(starts) - 1
		if i >= len(pages) {
			t.Errorf("request %d beyond the %d pages served", i+1, len(pages))
			_, _ = io.WriteString(w, `{"values":[],"isLastPage":true}`)
			return
		}
		_, _ = io.WriteString(w, pages[i])
	}))
	t.Cleanup(srv.Close)
	return srv, &starts
}

// Shapes taken from a Data Center instance: the desk id differs from its
// portal id, so the match has to be on the project key.
const (
	deskPage1 = `{"size":2,"start":0,"limit":2,"isLastPage":false,"values":[
		{"id":"93","projectId":"23401","projectKey":"MNT","projectName":"Maintenance"},
		{"id":"40","projectId":"19000","projectKey":"OPS","projectName":"Ops Desk"}]}`
	deskPage2 = `{"size":1,"start":2,"limit":2,"isLastPage":true,"values":[
		{"id":"32","projectId":"11400","projectKey":"REQ","projectName":"Service Request"}]}`
)

func TestServiceDeskFor_FindsDeskOnLaterPage(t *testing.T) {
	srv, starts := deskPages(t, deskPage1, deskPage2)

	desk, err := dcClient(srv.URL).ServiceDeskFor(context.Background(), "REQ")
	if err != nil {
		t.Fatalf("ServiceDeskFor: %v", err)
	}
	if desk == nil || desk.ID != "32" || desk.ProjectKey != "REQ" {
		t.Fatalf("desk = %+v, want id 32 for REQ", desk)
	}
	if got := strings.Join(*starts, ","); got != "0,2" {
		t.Fatalf("start offsets = %s, want 0,2", got)
	}
}

func TestServiceDeskFor_StopsAtFirstMatch(t *testing.T) {
	srv, starts := deskPages(t, deskPage1, deskPage2)

	desk, err := cloudClient(srv.URL).ServiceDeskFor(context.Background(), "MNT")
	if err != nil || desk == nil || desk.ID != "93" {
		t.Fatalf("desk = %+v, err = %v; want id 93", desk, err)
	}
	if len(*starts) != 1 {
		t.Fatalf("made %d requests, want 1", len(*starts))
	}
}

func TestServiceDeskFor_ProjectNotADesk(t *testing.T) {
	srv, _ := deskPages(t, deskPage1, deskPage2)

	desk, err := dcClient(srv.URL).ServiceDeskFor(context.Background(), "DEV")
	if err != nil || desk != nil {
		t.Fatalf("desk = %+v, err = %v; want nil, nil", desk, err)
	}
}

func TestServiceDeskFor_EmptyPageEndsWalk(t *testing.T) {
	srv, starts := deskPages(t, `{"values":[],"isLastPage":false}`)

	desk, err := dcClient(srv.URL).ServiceDeskFor(context.Background(), "REQ")
	if err != nil || desk != nil {
		t.Fatalf("desk = %+v, err = %v; want nil, nil", desk, err)
	}
	if len(*starts) != 1 {
		t.Fatalf("made %d requests, want 1", len(*starts))
	}
}

func TestServiceDeskFor_NotInstalledIsNotADesk(t *testing.T) {
	var cap capture
	srv := newServer(t, http.StatusNotFound, `<html>Not Found</html>`, &cap)

	desk, err := dcClient(srv.URL).ServiceDeskFor(context.Background(), "REQ")
	if err != nil || desk != nil {
		t.Fatalf("desk = %+v, err = %v; want nil, nil", desk, err)
	}
}

func TestServiceDeskFor_OtherErrorsSurface(t *testing.T) {
	var cap capture
	srv := newServer(t, http.StatusUnauthorized,
		`{"message":"Client must be authenticated to access this resource.","status-code":401}`, &cap)

	_, err := dcClient(srv.URL).ServiceDeskFor(context.Background(), "REQ")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("err = %v, want a 401 APIError", err)
	}
}

// Data Center leaves issueTypeId out of request types; Cloud sends it.
func TestRequestTypes_CollectsAllPages(t *testing.T) {
	srv, starts := pagedServer(t, "/rest/servicedeskapi/servicedesk/32/requesttype",
		`{"size":1,"start":0,"limit":1,"isLastPage":false,"values":[
			{"id":"914","name":"DNS Requests","description":"New and changed DNS records.","serviceDeskId":"32","groupIds":["225"]}]}`,
		`{"size":1,"start":1,"limit":1,"isLastPage":true,"values":[
			{"id":"920","name":"System Requests","description":"","issueTypeId":"10215","serviceDeskId":"32"}]}`)

	types, err := dcClient(srv.URL).RequestTypes(context.Background(), "32")
	if err != nil {
		t.Fatalf("RequestTypes: %v", err)
	}
	if len(types) != 2 || types[0].ID != "914" || types[1].Name != "System Requests" {
		t.Fatalf("types = %+v", types)
	}
	if types[0].IssueTypeID != "" || types[1].IssueTypeID != "10215" {
		t.Fatalf("issueTypeId = %q, %q; want empty and 10215", types[0].IssueTypeID, types[1].IssueTypeID)
	}
	if got := strings.Join(*starts, ","); got != "0,1" {
		t.Fatalf("start offsets = %s, want 0,1", got)
	}
}

func TestRequestTypes_ErrorSurfaces(t *testing.T) {
	var cap capture
	srv := newServer(t, http.StatusNotFound, `{"errorMessage":"Service desk not found"}`, &cap)

	if _, err := dcClient(srv.URL).RequestTypes(context.Background(), "999"); err == nil {
		t.Fatal("want an error for an unknown desk")
	}
}

// Shape taken from a Data Center instance, trimmed to one field of each kind.
func TestRequestTypeForm_PathAndDecoding(t *testing.T) {
	var cap capture
	srv := newServer(t, http.StatusOK, `{"canRaiseOnBehalfOf":true,"canAddRequestParticipants":true,
		"requestTypeFields":[
		{"fieldId":"customfield_32708","name":"Request Type","description":"","required":true,
		 "jiraSchema":{"type":"option","custom":"com.atlassian.jira.plugin.system.customfieldtypes:select","customId":32708},
		 "validValues":[{"value":"41613","label":"Network Access","children":[]}]},
		{"fieldId":"summary","name":"Summary","required":true,"jiraSchema":{"type":"string","system":"summary"},"validValues":[]}]}`, &cap)

	form, err := dcClient(srv.URL).RequestTypeForm(context.Background(), "32", "1195")
	if err != nil {
		t.Fatalf("RequestTypeForm: %v", err)
	}
	if cap.method != http.MethodGet || cap.path != "/rest/servicedeskapi/servicedesk/32/requesttype/1195/field" {
		t.Fatalf("request = %s %s", cap.method, cap.path)
	}
	if !form.CanRaiseOnBehalfOf || len(form.Fields) != 2 {
		t.Fatalf("form = %+v", form)
	}
	f := form.Fields[0]
	if f.FieldID != "customfield_32708" || !f.Required || f.Schema.Type != "option" ||
		len(f.ValidValues) != 1 || f.ValidValues[0].Value != "41613" || f.ValidValues[0].Label != "Network Access" {
		t.Fatalf("select field = %+v", f)
	}
	if form.Fields[1].Schema.System != "summary" {
		t.Fatalf("summary schema = %+v", form.Fields[1].Schema)
	}
}

// Response shape from the Data Center REST reference example, trimmed.
const createdRequestBody = `{"issueId":"107001","issueKey":"REQ-1","requestTypeId":"25","serviceDeskId":"10",
	"currentStatus":{"status":"Waiting for Support"},
	"_links":{"web":"https://jira.example.com/servicedesk/customer/portal/10/REQ-1",
		"self":"https://jira.example.com/rest/servicedeskapi/request/107001"}}`

func TestCreateRequest_PathBodyAndResult(t *testing.T) {
	var cap capture
	srv := newServer(t, http.StatusCreated, createdRequestBody, &cap)

	out, err := dcClient(srv.URL).CreateRequest(context.Background(), CreateRequestInput{
		ServiceDeskID: "10", RequestTypeID: "25", Summary: "Open port 443", Description: "line one\nline two",
		OnBehalfOf: "jane", Fields: map[string]any{"customfield_32708": map[string]any{"id": "41613"}},
	})
	if err != nil {
		t.Fatalf("CreateRequest: %v", err)
	}
	if cap.method != http.MethodPost || cap.path != "/rest/servicedeskapi/request" {
		t.Fatalf("request = %s %s", cap.method, cap.path)
	}
	if cap.exp != "opt-in" {
		t.Fatalf("X-ExperimentalApi = %q", cap.exp)
	}
	if cap.body["serviceDeskId"] != "10" || cap.body["requestTypeId"] != "25" || cap.body["raiseOnBehalfOf"] != "jane" {
		t.Fatalf("body = %v", cap.body)
	}
	values := cap.body["requestFieldValues"].(map[string]any)
	if values["summary"] != "Open port 443" || values["description"] != "line one\nline two" {
		t.Fatalf("summary/description = %v", values)
	}
	if sel, _ := values["customfield_32708"].(map[string]any); sel["id"] != "41613" {
		t.Fatalf("select value = %v", values["customfield_32708"])
	}
	if out.IssueKey != "REQ-1" || out.IssueID != "107001" ||
		out.URL != "https://jira.example.com/servicedesk/customer/portal/10/REQ-1" {
		t.Fatalf("result = %+v", out)
	}
}

func TestCreateRequest_FieldsCannotReplaceSummaryOrDescription(t *testing.T) {
	var cap capture
	srv := newServer(t, http.StatusCreated, createdRequestBody, &cap)

	_, err := cloudClient(srv.URL).CreateRequest(context.Background(), CreateRequestInput{
		ServiceDeskID: "10", RequestTypeID: "25", Summary: "real",
		Fields: map[string]any{"summary": "forged", "description": "forged"},
	})
	if err != nil {
		t.Fatalf("CreateRequest: %v", err)
	}
	values := cap.body["requestFieldValues"].(map[string]any)
	if values["summary"] != "real" {
		t.Fatalf("summary = %v, want real", values["summary"])
	}
	if _, ok := values["description"]; ok {
		t.Fatalf("an empty description must be omitted, got %v", values["description"])
	}
	if _, ok := cap.body["raiseOnBehalfOf"]; ok {
		t.Fatal("raiseOnBehalfOf must be omitted when empty")
	}
}

func TestCreateRequest_FallsBackToBrowseURL(t *testing.T) {
	var cap capture
	srv := newServer(t, http.StatusCreated, `{"issueId":"1","issueKey":"REQ-2"}`, &cap)

	out, err := dcClient(srv.URL).CreateRequest(context.Background(), CreateRequestInput{ServiceDeskID: "10", RequestTypeID: "25", Summary: "s"})
	if err != nil || out.URL != srv.URL+"/browse/REQ-2" {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
}

func TestCreateRequest_ErrorsSurface(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"forbidden": {http.StatusForbidden,
			`{"errorMessage":"no permission","i18nErrorMessage":{}}`, "HTTP 403"},
		"no key": {http.StatusCreated, `{"issueId":"1"}`, "without an issue key"},
	} {
		var cap capture
		srv := newServer(t, tc.status, tc.body, &cap)
		_, err := dcClient(srv.URL).CreateRequest(context.Background(), CreateRequestInput{ServiceDeskID: "10", RequestTypeID: "25", Summary: "s"})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
