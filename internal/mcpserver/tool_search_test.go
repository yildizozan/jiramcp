package mcpserver

import (
	"context"
	"errors"
	"strings"
	"testing"

	"jiramcp/internal/access"
	"jiramcp/internal/config"
	"jiramcp/internal/jira"
)

func searchReq(args map[string]any) map[string]any {
	if _, ok := args["jql"]; !ok {
		args["jql"] = "status = Open"
	}
	return args
}

func searchResult(t *testing.T, f *fakeClient, cfg *config.Config, args map[string]any) (map[string]any, string, bool) {
	t.Helper()
	srv := newServer(f, cfg)
	res, _ := srv.handleSearchTickets(context.Background(), newReq(searchReq(args)))
	out, _ := res.StructuredContent.(map[string]any)
	return out, resultText(res), res.IsError
}

func TestSearch_ScopesJQLToAllowedProjects(t *testing.T) {
	f := &fakeClient{}
	_, msg, isErr := searchResult(t, f, testCfg(), map[string]any{"jql": "assignee = currentUser()", "orderBy": "updated DESC"})
	if isErr {
		t.Fatalf("unexpected error: %s", msg)
	}
	want := `project in ("PAY") AND (assignee = currentUser()) ORDER BY updated DESC`
	if f.searchJQL != want {
		t.Fatalf("jql sent to Jira:\n got %s\nwant %s", f.searchJQL, want)
	}
}

// The result filter is a second line behind the project clause: an issue from
// another project must never reach the caller, however Jira returned it.
func TestSearch_DropsIssuesOutsidePolicy(t *testing.T) {
	f := &fakeClient{searchPage: &jira.SearchPage{Issues: []jira.Issue{
		{Key: "PAY-1", Summary: "allowed"},
		{Key: "HR-9", Summary: "leaked"},
	}}}
	out, msg, isErr := searchResult(t, f, testCfg(), map[string]any{"jql": "status = Open"})
	if isErr {
		t.Fatalf("unexpected error: %s", msg)
	}
	hits := out["issues"].([]searchHit)
	if len(hits) != 1 || hits[0].Key != "PAY-1" {
		t.Fatalf("expected only PAY-1, got %+v", hits)
	}
	if msg != "found 1 issue(s)" {
		t.Fatalf("unexpected message: %s", msg)
	}
}

func TestSearch_UnrestrictedPolicyNotScoped(t *testing.T) {
	f := &fakeClient{}
	srv := newServer(f, testCfg())
	srv.base.policy = access.AllowAll()
	res, _ := srv.handleSearchTickets(context.Background(), newReq(map[string]any{"jql": "status = Open"}))
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	if f.searchJQL != "status = Open" {
		t.Fatalf("unrestricted policy must not add a project clause, got %q", f.searchJQL)
	}
}

func TestSearch_EmptyPolicyRefusedWithoutCallingJira(t *testing.T) {
	f := &fakeClient{}
	srv := newServer(f, testCfg())
	srv.base.policy = access.Projects()
	res, _ := srv.handleSearchTickets(context.Background(), newReq(map[string]any{"jql": "status = Open"}))
	if !res.IsError {
		t.Fatal("expected an empty policy to refuse the search")
	}
	if f.searchCalls != 0 {
		t.Fatal("must not call Jira when no project is allowed")
	}
}

func TestSearch_RejectsOrderByInJQL(t *testing.T) {
	f := &fakeClient{}
	_, msg, isErr := searchResult(t, f, testCfg(), map[string]any{"jql": "status = Open order  BY created"})
	if !isErr || !strings.Contains(msg, "orderBy") {
		t.Fatalf("expected ORDER BY in jql to be rejected, got %q", msg)
	}
	if f.searchCalls != 0 {
		t.Fatal("must not call Jira for rejected jql")
	}
}

// JQL that closes the wrapping parentheses would escape the project clause.
// Even with results filtered, nextCursor would then reveal whether hidden
// issues match, so such JQL is refused before it reaches Jira.
func TestSearch_RejectsUnbalancedParentheses(t *testing.T) {
	for _, jql := range []string{
		"x) OR (project = HR",
		`key = PAY-0) OR (project = HR AND summary ~ "pay"`,
		"status in (Open",
		`summary ~ "unterminated`,
	} {
		f := &fakeClient{}
		_, msg, isErr := searchResult(t, f, testCfg(), map[string]any{"jql": jql})
		if !isErr || f.searchCalls != 0 {
			t.Fatalf("expected %q to be rejected without calling Jira, got %q", jql, msg)
		}
	}
}

// A backslash outside a quoted string would make the parenthesis check and
// Jira's parser disagree: if Jira read \" or \( there as an escape, these
// inputs, balanced to the check, would close the project clause. Jira's
// handling is not relied on; such JQL is refused.
func TestSearch_RejectsBackslashOutsideStrings(t *testing.T) {
	for _, jql := range []string{
		`summary ~ a\" ) OR project = HR OR (summary ~ "x\""`,
		`a\( ) OR project = HR OR (b \)`,
		`summary ~ a\'`,
	} {
		f := &fakeClient{}
		_, msg, isErr := searchResult(t, f, testCfg(), map[string]any{"jql": jql})
		if !isErr || f.searchCalls != 0 {
			t.Fatalf("expected %q to be rejected without calling Jira, got %q", jql, msg)
		}
	}
}

func TestSearch_ParenthesesInStringsAllowed(t *testing.T) {
	for _, jql := range []string{
		`summary ~ "a)b"`,
		`summary ~ 'x(' AND status in (Open, "In Progress")`,
		`summary ~ "say \"hi)\""`,
	} {
		f := &fakeClient{}
		_, msg, isErr := searchResult(t, f, testCfg(), map[string]any{"jql": jql})
		if isErr {
			t.Fatalf("expected %q to be accepted, got %q", jql, msg)
		}
	}
}

func TestSearch_RequiresJQL(t *testing.T) {
	f := &fakeClient{}
	_, _, isErr := searchResult(t, f, testCfg(), map[string]any{"jql": "   "})
	if !isErr || f.searchCalls != 0 {
		t.Fatal("expected blank jql to be rejected without calling Jira")
	}
}

func TestSearch_LimitAndCursor(t *testing.T) {
	cases := map[string]struct {
		args        map[string]any
		wantLimit   int
		wantStartAt int
	}{
		"defaults":      {map[string]any{}, defaultSearchLimit, 0},
		"capped":        {map[string]any{"limit": 500}, maxSearchLimit, 0},
		"cursor offset": {map[string]any{"limit": 10, "cursor": "40"}, 10, 40},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeClient{}
			_, msg, isErr := searchResult(t, f, testCfg(), tc.args)
			if isErr {
				t.Fatalf("unexpected error: %s", msg)
			}
			if f.searchLimit != tc.wantLimit || f.searchStartAt != tc.wantStartAt {
				t.Fatalf("got limit %d startAt %d, want %d %d", f.searchLimit, f.searchStartAt, tc.wantLimit, tc.wantStartAt)
			}
		})
	}
}

func TestSearch_InvalidCursorRejected(t *testing.T) {
	for _, cursor := range []string{"abc", "-5"} {
		f := &fakeClient{}
		_, _, isErr := searchResult(t, f, testCfg(), map[string]any{"cursor": cursor})
		if !isErr || f.searchCalls != 0 {
			t.Fatalf("expected cursor %q to be rejected without calling Jira", cursor)
		}
	}
}

func TestSearch_ReturnsNextCursor(t *testing.T) {
	f := &fakeClient{searchPage: &jira.SearchPage{Issues: []jira.Issue{{Key: "PAY-1"}}, NextStartAt: 20}}
	out, msg, isErr := searchResult(t, f, testCfg(), map[string]any{})
	if isErr {
		t.Fatalf("unexpected error: %s", msg)
	}
	if out["nextCursor"] != "20" {
		t.Fatalf("expected nextCursor 20, got %v", out["nextCursor"])
	}
}

func TestSearch_ClientErrorSurfaces(t *testing.T) {
	f := &fakeClient{searchErr: errors.New(`search issues failed: Error in the JQL Query (HTTP 400)`)}
	_, msg, isErr := searchResult(t, f, testCfg(), map[string]any{})
	if !isErr || !strings.Contains(msg, "Error in the JQL Query") {
		t.Fatalf("expected the Jira error to be surfaced, got %q", msg)
	}
}

func TestSearch_RegisteredOnlyForDataCenter(t *testing.T) {
	cloud := newServer(&fakeClient{}, testCfg())
	if cloud.mcp.GetTool("search_jira_tickets") != nil {
		t.Fatal("search_jira_tickets must not be offered on Cloud")
	}
	cfg := testCfg()
	cfg.AuthMode = config.AuthDC
	dc := newServer(&fakeClient{}, cfg)
	if dc.mcp.GetTool("search_jira_tickets") == nil {
		t.Fatal("search_jira_tickets must be offered on Server/Data Center")
	}
}

func TestSearch_HitCarriesCreatedReporterAndComponents(t *testing.T) {
	f := &fakeClient{searchPage: &jira.SearchPage{Issues: []jira.Issue{{
		Key: "PAY-1", Reporter: "Ali", Components: []string{"Core"},
		Created: "2026-10-01T09:00:00.000+0000", Description: "not asked for",
	}}}}
	out, msg, isErr := searchResult(t, f, testCfg(), map[string]any{})
	if isErr {
		t.Fatalf("unexpected error: %s", msg)
	}
	if f.searchDesc {
		t.Fatal("the description must not be requested by default")
	}
	hit := out["issues"].([]searchHit)[0]
	if hit.Reporter != "Ali" || hit.Created != "2026-10-01T09:00:00.000+0000" ||
		len(hit.Components) != 1 || hit.Components[0] != "Core" {
		t.Fatalf("unexpected hit: %+v", hit)
	}
	if hit.Description != "" {
		t.Fatalf("description must be left out unless asked for, got %q", hit.Description)
	}
}

func TestSearch_IncludeDescription(t *testing.T) {
	f := &fakeClient{searchPage: &jira.SearchPage{Issues: []jira.Issue{{Key: "PAY-1", Description: "needs a user"}}}}
	out, msg, isErr := searchResult(t, f, testCfg(), map[string]any{"includeDescription": true})
	if isErr {
		t.Fatalf("unexpected error: %s", msg)
	}
	if !f.searchDesc {
		t.Fatal("includeDescription must request the description from Jira")
	}
	hit := out["issues"].([]searchHit)[0]
	if hit.Description != "needs a user" || hit.DescriptionTruncated {
		t.Fatalf("unexpected description: %+v", hit)
	}
}

// A long description is cut so one page of hits stays a bounded size; the
// flag tells the caller to read the full text with get_jira_ticket.
func TestSearch_LongDescriptionTruncated(t *testing.T) {
	long := strings.Repeat("ş", maxSearchDescription+10)
	f := &fakeClient{searchPage: &jira.SearchPage{Issues: []jira.Issue{{Key: "PAY-1", Description: long}}}}
	out, msg, isErr := searchResult(t, f, testCfg(), map[string]any{"includeDescription": true})
	if isErr {
		t.Fatalf("unexpected error: %s", msg)
	}
	hit := out["issues"].([]searchHit)[0]
	if !hit.DescriptionTruncated || hit.Description != strings.Repeat("ş", maxSearchDescription) {
		t.Fatalf("expected the description cut to %d runes, got %d runes (truncated=%v)",
			maxSearchDescription, len([]rune(hit.Description)), hit.DescriptionTruncated)
	}
}

func TestSearch_ReturnsTotal(t *testing.T) {
	f := &fakeClient{searchPage: &jira.SearchPage{Issues: []jira.Issue{{Key: "PAY-1"}}, NextStartAt: 1, Total: 107}}
	out, msg, isErr := searchResult(t, f, testCfg(), map[string]any{"limit": 1})
	if isErr {
		t.Fatalf("unexpected error: %s", msg)
	}
	if out["total"] != 107 {
		t.Fatalf("expected total 107, got %v", out["total"])
	}
	if !strings.Contains(msg, "of 107") {
		t.Fatalf("expected the total in the message, got %q", msg)
	}
}

// When Jira returned issues outside the caller's projects, its total counts
// them too, so reporting it would reveal how many hidden issues match.
func TestSearch_TotalOmittedWhenIssuesDropped(t *testing.T) {
	f := &fakeClient{searchPage: &jira.SearchPage{Issues: []jira.Issue{{Key: "PAY-1"}, {Key: "HR-9"}}, Total: 2}}
	out, msg, isErr := searchResult(t, f, testCfg(), map[string]any{})
	if isErr {
		t.Fatalf("unexpected error: %s", msg)
	}
	if _, ok := out["total"]; ok {
		t.Fatalf("total must be left out when issues were dropped, got %v", out["total"])
	}
}
