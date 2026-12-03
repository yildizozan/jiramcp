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
	var starts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/servicedeskapi/servicedesk" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got == "" {
			t.Error("request sent without Authorization")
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
