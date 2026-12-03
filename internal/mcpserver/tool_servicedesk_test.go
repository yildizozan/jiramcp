package mcpserver

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"jiramcp/internal/access"
	"jiramcp/internal/jira"
)

// payDesk makes PAY, the project testCfg allows, a service desk whose id
// differs from anything a caller could guess from the project.
func payDesk() map[string]*jira.ServiceDesk {
	return map[string]*jira.ServiceDesk{"PAY": {ID: "77", ProjectKey: "PAY"}}
}

func TestListRequestTypes_ListsTypesOfTheProjectsDesk(t *testing.T) {
	f := &fakeClient{desks: payDesk(), requestTypes: []jira.RequestType{
		{ID: "914", Name: "DNS Requests"}, {ID: "920", Name: "System Requests"},
	}}

	res, _ := newServer(f, testCfg()).handleListRequestTypes(context.Background(),
		newReq(map[string]any{"project": " pay "}))
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	if f.gotDeskID != "77" {
		t.Fatalf("request types read from desk %q, want the project's desk 77", f.gotDeskID)
	}
	if !strings.Contains(resultText(res), "found 2 request type(s) in PAY") {
		t.Fatalf("unexpected result: %s", resultText(res))
	}
}

func TestListRequestTypes_UnallowedProjectBlocked(t *testing.T) {
	f := &fakeClient{desks: map[string]*jira.ServiceDesk{"HR": {ID: "5", ProjectKey: "HR"}}}

	res, _ := newServer(f, testCfg()).handleListRequestTypes(context.Background(),
		newReq(map[string]any{"project": "HR"}))
	if !res.IsError || !strings.Contains(resultText(res), "not allowed") {
		t.Fatalf("want a policy error, got: %s", resultText(res))
	}
	if f.gotDeskID != "" {
		t.Fatal("a desk outside the policy must not be read")
	}
}

func TestListRequestTypes_ProjectNotADesk(t *testing.T) {
	res, _ := newServer(&fakeClient{}, testCfg()).handleListRequestTypes(context.Background(),
		newReq(map[string]any{"project": "PAY"}))
	if !res.IsError || !strings.Contains(resultText(res), "not a Jira Service Management service desk") {
		t.Fatalf("want a not-a-desk error, got: %s", resultText(res))
	}
}

func TestListRequestTypes_ClientErrorsSurface(t *testing.T) {
	for name, f := range map[string]*fakeClient{
		"desk lookup":   {deskErr: errors.New("list service desks failed")},
		"request types": {desks: payDesk(), requestTypesErr: errors.New("list request types failed")},
	} {
		res, _ := newServer(f, testCfg()).handleListRequestTypes(context.Background(),
			newReq(map[string]any{"project": "PAY"}))
		if !res.IsError || !strings.Contains(resultText(res), "failed") {
			t.Fatalf("%s: want the client error, got: %s", name, resultText(res))
		}
	}
}

func TestResolveRequestType(t *testing.T) {
	types := []jira.RequestType{
		{ID: "914", Name: "DNS Requests"},
		{ID: "920", Name: "System Requests"},
		{ID: "926", Name: "Security"},
		{ID: "1300", Name: "security"},
	}
	for _, tc := range []struct {
		ref, wantID, wantErr string
	}{
		{ref: "920", wantID: "920"},
		{ref: " dns requests ", wantID: "914"},
		{ref: "Security", wantErr: "matches 2 request types in PAY (ids 926, 1300); pass the id"},
		{ref: "Backup", wantErr: `request type "Backup" not found in PAY; request types: DNS Requests, System Requests, Security, security`},
	} {
		rt, err := resolveRequestType(types, tc.ref, "PAY")
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("%q: err = %v, want %q", tc.ref, err, tc.wantErr)
			}
			continue
		}
		if err != nil || rt.ID != tc.wantID {
			t.Fatalf("%q: got %+v, %v; want id %s", tc.ref, rt, err, tc.wantID)
		}
	}
}

func TestResolveRequestType_CapsListedNames(t *testing.T) {
	var types []jira.RequestType
	for i := 0; i < maxListedRequestTypes+3; i++ {
		types = append(types, jira.RequestType{ID: strconv.Itoa(i), Name: "Type " + strconv.Itoa(i)})
	}
	_, err := resolveRequestType(types, "nope", "PAY")
	if err == nil || !strings.Contains(err.Error(), "and 3 more; see list_request_types") ||
		strings.Contains(err.Error(), "Type 10") {
		t.Fatalf("err = %v", err)
	}
}

func TestListRequestTypeFields_ReadsTheResolvedForm(t *testing.T) {
	f := &fakeClient{
		desks:        payDesk(),
		requestTypes: []jira.RequestType{{ID: "1195", Name: "Network & Security Services"}},
		form: &jira.RequestTypeForm{CanRaiseOnBehalfOf: true, Fields: []jira.RequestTypeField{
			{FieldID: "customfield_32708", Name: "Request Type", Required: true,
				Schema: jira.FieldSchema{Type: "option"}, ValidValues: []jira.FieldValue{{Value: "41613", Label: "Network Access"}}},
			{FieldID: "description", Name: "Description"},
		}},
	}

	res, _ := newServer(f, testCfg()).handleListRequestTypeFields(context.Background(),
		newReq(map[string]any{"project": "PAY", "request_type": "network & security services"}))
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	if f.gotFormDeskID != "77" || f.gotFormTypeID != "1195" {
		t.Fatalf("form read for desk %q type %q, want 77/1195", f.gotFormDeskID, f.gotFormTypeID)
	}
	if !strings.Contains(resultText(res), "Network & Security Services in PAY has 2 field(s), 1 required") {
		t.Fatalf("unexpected result: %s", resultText(res))
	}
}

// A request type id from another desk is not on this desk's list, so its
// form is never read.
func TestListRequestTypeFields_ForeignRequestTypeRefused(t *testing.T) {
	f := &fakeClient{desks: payDesk(), requestTypes: []jira.RequestType{{ID: "914", Name: "DNS Requests"}},
		form: &jira.RequestTypeForm{}}

	res, _ := newServer(f, testCfg()).handleListRequestTypeFields(context.Background(),
		newReq(map[string]any{"project": "PAY", "request_type": "5001"}))
	if !res.IsError || !strings.Contains(resultText(res), "not found in PAY") {
		t.Fatalf("want a not-found error, got: %s", resultText(res))
	}
	if f.gotFormTypeID != "" {
		t.Fatal("the form of a request type outside the desk must not be read")
	}
}

func TestListRequestTypeFields_PolicyAndDeskChecksComeFirst(t *testing.T) {
	f := &fakeClient{requestTypes: []jira.RequestType{{ID: "1", Name: "x"}}, form: &jira.RequestTypeForm{}}
	srv := newServer(f, testCfg())

	res, _ := srv.handleListRequestTypeFields(context.Background(),
		newReq(map[string]any{"project": "HR", "request_type": "1"}))
	if !res.IsError || !strings.Contains(resultText(res), "not allowed") {
		t.Fatalf("want a policy error, got: %s", resultText(res))
	}
	res, _ = srv.handleListRequestTypeFields(context.Background(),
		newReq(map[string]any{"project": "PAY", "request_type": "1"}))
	if !res.IsError || !strings.Contains(resultText(res), "not a Jira Service Management service desk") {
		t.Fatalf("want a not-a-desk error, got: %s", resultText(res))
	}
	if f.gotFormTypeID != "" {
		t.Fatal("no form may be read before the policy and desk checks pass")
	}
}

func TestListRequestTypeFields_FormErrorSurfaces(t *testing.T) {
	f := &fakeClient{desks: payDesk(), requestTypes: []jira.RequestType{{ID: "1", Name: "x"}},
		formErr: errors.New("get request type fields failed")}

	res, _ := newServer(f, testCfg()).handleListRequestTypeFields(context.Background(),
		newReq(map[string]any{"project": "PAY", "request_type": "1"}))
	if !res.IsError || !strings.Contains(resultText(res), "get request type fields failed") {
		t.Fatalf("want the client error, got: %s", resultText(res))
	}
}

// Jira's flag describes the service account in the shared-account modes; a
// caller outside the on-behalf group must still be told no.
func TestListRequestTypeFields_OnBehalfNeedsTheCallersRightToo(t *testing.T) {
	f := &fakeClient{desks: payDesk(), requestTypes: []jira.RequestType{{ID: "1", Name: "x"}},
		form: &jira.RequestTypeForm{CanRaiseOnBehalfOf: true}}
	srv := newServer(f, testCfg())

	for _, tc := range []struct {
		onBehalf bool
		want     bool
	}{{onBehalf: false, want: false}, {onBehalf: true, want: true}} {
		ctx := withPrincipal(context.Background(),
			&principal{client: f, policy: access.Projects("PAY"), caller: "jane", onBehalf: tc.onBehalf})
		res, _ := srv.handleListRequestTypeFields(ctx, newReq(map[string]any{"project": "PAY", "request_type": "1"}))
		if res.IsError {
			t.Fatalf("unexpected error: %s", resultText(res))
		}
		got := res.StructuredContent.(map[string]any)["canRaiseOnBehalfOf"]
		if got != tc.want {
			t.Fatalf("onBehalf=%v: canRaiseOnBehalfOf = %v, want %v", tc.onBehalf, got, tc.want)
		}
	}
}
