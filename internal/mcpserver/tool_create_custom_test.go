package mcpserver

import (
	"context"
	"errors"
	"strings"
	"testing"

	"jiramcp/internal/config"
	"jiramcp/internal/jira"
)

// customCfg is testCfg with a team that sets one custom field itself.
func customCfg() *config.Config {
	cfg := testCfg()
	cfg.Teams.Teams["payments"] = config.TeamConfig{
		ProjectKey: "PAY",
		Fields:     map[string]any{"customfield_100": map[string]any{"value": "Payments"}},
	}
	return cfg
}

func customFake(meta *jira.CreateMeta) *fakeClient {
	return &fakeClient{
		users:      []jira.User{{AccountID: "acc-1", Email: "alice@yildizozan.com", Active: true}},
		issueTypes: []jira.IssueType{{ID: "10001", Name: "Task"}},
		meta:       meta,
	}
}

func customArgs(fields any) map[string]any {
	return map[string]any{"summary": "s", "reporter": "alice@yildizozan.com", "team": "payments", "custom_fields": fields}
}

func TestCreate_CustomFieldsMergedWithTeamFields(t *testing.T) {
	f := customFake(metaWith("summary", "project", "issuetype", "reporter", "customfield_100", "customfield_200"))
	res, _ := newServer(f, customCfg()).handleCreateTicket(context.Background(),
		newReq(customArgs(map[string]any{"customfield_200": map[string]any{"id": "10112"}})))
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	got := f.created.ExtraFields
	if len(got) != 2 || got["customfield_100"] == nil {
		t.Fatalf("extra fields = %v, want the team field and the caller's", got)
	}
	if sel, _ := got["customfield_200"].(map[string]any); sel["id"] != "10112" {
		t.Fatalf("customfield_200 = %v", got["customfield_200"])
	}
}

func TestCreate_CustomFieldsRefused(t *testing.T) {
	meta := metaWith("summary", "project", "issuetype", "reporter", "customfield_100", "customfield_200")
	for name, tc := range map[string]struct {
		fields any
		want   string
	}{
		"core field":        {map[string]any{"reporter": map[string]any{"name": "boss"}}, `"reporter" is not a custom field id`},
		"project":           {map[string]any{"project": map[string]any{"key": "HR"}}, `"project" is not a custom field id`},
		"malformed id":      {map[string]any{"customfield_x": "v"}, `"customfield_x" is not a custom field id`},
		"team field":        {map[string]any{"customfield_100": "other"}, "customfield_100 is set by the team mapping"},
		"not on the screen": {map[string]any{"customfield_300": "v"}, "custom_fields: customfield_300 is not on the create screen"},
		"not an object":     {"customfield_200=v", "custom_fields must be an object"},
	} {
		f := customFake(meta)
		res, _ := newServer(f, customCfg()).handleCreateTicket(context.Background(), newReq(customArgs(tc.fields)))
		if !res.IsError || !strings.Contains(resultText(res), tc.want) {
			t.Fatalf("%s: got %s, want %q", name, resultText(res), tc.want)
		}
		if f.created != nil {
			t.Fatalf("%s: nothing may be created", name)
		}
	}
}

// Without create metadata (Data Center) the screen check is skipped and
// Jira's own validation decides, as for every other field.
func TestCreate_CustomFieldsWithoutMetadataFailOpen(t *testing.T) {
	f := customFake(nil)
	f.metaErr = errors.New("createmeta pre-validation is skipped on Jira Server/Data Center")
	res, _ := newServer(f, customCfg()).handleCreateTicket(context.Background(),
		newReq(customArgs(map[string]any{"customfield_300": "v"})))
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	if f.created.ExtraFields["customfield_300"] != "v" {
		t.Fatalf("extra fields = %v", f.created.ExtraFields)
	}
}
