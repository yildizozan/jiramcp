package mcpserver

import (
	"context"
	"errors"
	"strings"
	"testing"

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
