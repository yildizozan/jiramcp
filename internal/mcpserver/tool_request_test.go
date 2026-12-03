package mcpserver

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"jiramcp/internal/access"
	"jiramcp/internal/jira"
)

// requestFake is a PAY service desk with one request type whose form has a
// required select, an optional text field, an attachment and organizations.
func requestFake() *fakeClient {
	return &fakeClient{
		desks:        payDesk(),
		users:        []jira.User{{AccountID: "acc-1", DisplayName: "Alice", Email: "alice@yildizozan.com", Active: true}},
		requestTypes: []jira.RequestType{{ID: "1195", Name: "Network Services"}},
		form: &jira.RequestTypeForm{CanRaiseOnBehalfOf: true, Fields: []jira.RequestTypeField{
			{FieldID: "summary", Name: "Summary", Required: true, Schema: jira.FieldSchema{Type: "string", System: "summary"}},
			{FieldID: "description", Name: "Description", Schema: jira.FieldSchema{Type: "string", System: "description"}},
			{FieldID: "customfield_1", Name: "Request Type", Required: true,
				Schema: jira.FieldSchema{Type: "option", Custom: "com.atlassian.jira.plugin.system.customfieldtypes:select"}},
			{FieldID: "customfield_2", Name: "Source IP", Schema: jira.FieldSchema{Type: "string"}},
			{FieldID: "attachment", Name: "Attachment", Schema: jira.FieldSchema{Type: "array", System: "attachment"}},
			{FieldID: "customfield_3", Name: "Organizations",
				Schema: jira.FieldSchema{Type: "array", Custom: "com.atlassian.servicedesk:sd-request-groups"}},
		}},
	}
}

// asSelf runs the call as a caller with their own token: they file as
// themselves and are not in the on-behalf group.
func asSelf(f *fakeClient) context.Context {
	return withPrincipal(context.Background(),
		&principal{client: f, policy: access.Projects("PAY"), self: "jane", caller: "jane"})
}

func requestArgs(extra map[string]any) map[string]any {
	args := map[string]any{
		"project": "PAY", "request_type": "network services", "summary": "Open port 443",
		"fields": map[string]any{"customfield_1": map[string]any{"id": "41613"}},
	}
	for k, v := range extra {
		args[k] = v
	}
	return args
}

func TestCreateServiceRequest_AsSelf(t *testing.T) {
	f := requestFake()
	res, _ := newServer(f, testCfg()).handleCreateServiceRequest(asSelf(f),
		newReq(requestArgs(map[string]any{"description": "from 10.0.0.1"})))
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	in := f.createdRequest
	if in == nil || in.ServiceDeskID != "77" || in.RequestTypeID != "1195" ||
		in.Summary != "Open port 443" || in.Description != "from 10.0.0.1" {
		t.Fatalf("request = %+v", in)
	}
	if in.OnBehalfOf != "" {
		t.Fatalf("filing as yourself must not send raiseOnBehalfOf, got %q", in.OnBehalfOf)
	}
	if sel, _ := in.Fields["customfield_1"].(map[string]any); sel["id"] != "41613" {
		t.Fatalf("fields = %v", in.Fields)
	}
	if !strings.Contains(resultText(res), "Created PAY-9 (Network Services) in PAY for jane") {
		t.Fatalf("unexpected result: %s", resultText(res))
	}
}

func TestCreateServiceRequest_OnBehalfOf(t *testing.T) {
	f := requestFake()
	// The default principal is a shared service account in the on-behalf group.
	res, _ := newServer(f, testCfg()).handleCreateServiceRequest(context.Background(),
		newReq(requestArgs(map[string]any{"on_behalf_of": "alice@yildizozan.com"})))
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	if f.createdRequest.OnBehalfOf != "acc-1" {
		t.Fatalf("raiseOnBehalfOf = %q, want acc-1", f.createdRequest.OnBehalfOf)
	}
}

func TestCreateServiceRequest_OnBehalfRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		ctx  func(*fakeClient) context.Context
		args map[string]any
		jira bool
		want string
	}{
		"shared account needs a person": {
			ctx: func(*fakeClient) context.Context { return context.Background() }, args: requestArgs(nil),
			jira: true, want: "on_behalf_of is required"},
		"caller outside on-behalf group": {
			ctx: asSelf, args: requestArgs(map[string]any{"on_behalf_of": "alice@yildizozan.com"}),
			jira: true, want: "on_behalf_of: you may only file tickets as yourself"},
		"jira refuses the service account": {
			ctx:  func(*fakeClient) context.Context { return context.Background() },
			args: requestArgs(map[string]any{"on_behalf_of": "alice@yildizozan.com"}),
			jira: false, want: "Jira does not let this server's account raise Network Services requests on behalf of others in PAY"},
	} {
		f := requestFake()
		f.form.CanRaiseOnBehalfOf = tc.jira
		res, _ := newServer(f, testCfg()).handleCreateServiceRequest(tc.ctx(f), newReq(tc.args))
		if !res.IsError || !strings.Contains(resultText(res), tc.want) {
			t.Fatalf("%s: got %s, want %q", name, resultText(res), tc.want)
		}
		if f.createdRequest != nil {
			t.Fatalf("%s: nothing may be created", name)
		}
	}
}

func TestCreateServiceRequest_FieldChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		fields any
		want   string
	}{
		"unknown field":     {map[string]any{"customfield_1": "x", "customfield_9": "x", "reporter": "x"}, "fields: customfield_9, reporter not on the Network Services form"},
		"summary in fields": {map[string]any{"customfield_1": "x", "summary": "x"}, "fields: pass summary as its own parameter"},
		"attachment":        {map[string]any{"customfield_1": "x", "attachment": []any{"a"}}, "Attachment (attachment) cannot be set"},
		"organizations":     {map[string]any{"customfield_1": "x", "customfield_3": []any{1}}, "Organizations (customfield_3) cannot be set"},
		"missing required":  {map[string]any{"customfield_2": "10.0.0.1"}, "missing required field(s) for Network Services: Request Type (customfield_1)"},
		"no fields at all":  {nil, "missing required field(s)"},
		"fields not object": {"customfield_1=x", "fields must be an object"},
	} {
		f := requestFake()
		args := requestArgs(nil)
		if tc.fields == nil {
			delete(args, "fields")
		} else {
			args["fields"] = tc.fields
		}
		res, _ := newServer(f, testCfg()).handleCreateServiceRequest(asSelf(f), newReq(args))
		if !res.IsError || !strings.Contains(resultText(res), tc.want) {
			t.Fatalf("%s: got %s, want %q", name, resultText(res), tc.want)
		}
		if f.createdRequest != nil {
			t.Fatalf("%s: nothing may be created", name)
		}
	}
}

func TestCreateServiceRequest_ScopeChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		f    func() *fakeClient
		args map[string]any
		want string
	}{
		"project outside policy": {requestFake, requestArgs(map[string]any{"project": "HR"}), "not allowed"},
		"project not a desk": {func() *fakeClient { f := requestFake(); f.desks = nil; return f },
			requestArgs(nil), "not a Jira Service Management service desk"},
		"request type of another desk": {requestFake, requestArgs(map[string]any{"request_type": "5001"}), "not found in PAY"},
	} {
		f := tc.f()
		res, _ := newServer(f, testCfg()).handleCreateServiceRequest(asSelf(f), newReq(tc.args))
		if !res.IsError || !strings.Contains(resultText(res), tc.want) {
			t.Fatalf("%s: got %s, want %q", name, resultText(res), tc.want)
		}
		if f.createdRequest != nil || f.gotFormTypeID != "" {
			t.Fatalf("%s: no form may be read and nothing created", name)
		}
	}
}

func TestCreateServiceRequest_CreateErrorSurfaces(t *testing.T) {
	f := requestFake()
	f.requestErr = errors.New("create request failed: permission denied (HTTP 403)")
	res, _ := newServer(f, testCfg()).handleCreateServiceRequest(asSelf(f), newReq(requestArgs(nil)))
	if !res.IsError || !strings.Contains(resultText(res), "HTTP 403") {
		t.Fatalf("want the client error, got: %s", resultText(res))
	}
}

func TestCreateServiceRequest_AuditNamesTheCaller(t *testing.T) {
	var buf bytes.Buffer
	f := requestFake()
	srv := New(testCfg(), f, "", slog.New(slog.NewTextHandler(&buf, nil)), "test")

	res, _ := srv.handleCreateServiceRequest(asSelf(f), newReq(requestArgs(nil)))
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(res))
	}
	line := buf.String()
	for _, want := range []string{"request created", "caller=jane", "key=PAY-9", "raisedFor=jane"} {
		if !strings.Contains(line, want) {
			t.Fatalf("audit line lacks %q: %s", want, line)
		}
	}
}

// A form that hides summary or description makes Jira refuse a value for
// them; the tool says so before posting.
func TestCreateServiceRequest_HiddenSummaryOrDescription(t *testing.T) {
	for name, tc := range map[string]struct {
		drop, desc, want string
	}{
		"description":         {drop: "description", desc: "x", want: "description: the Network Services form has no description field"},
		"summary":             {drop: "summary", want: "the Network Services form has no summary field"},
		"description omitted": {drop: "description"},
	} {
		f := requestFake()
		var kept []jira.RequestTypeField
		for _, fld := range f.form.Fields {
			if fld.FieldID != tc.drop {
				kept = append(kept, fld)
			}
		}
		f.form.Fields = kept
		args := requestArgs(nil)
		if tc.desc != "" {
			args["description"] = tc.desc
		}
		res, _ := newServer(f, testCfg()).handleCreateServiceRequest(asSelf(f), newReq(args))
		if tc.want == "" {
			if res.IsError {
				t.Fatalf("%s: unexpected error: %s", name, resultText(res))
			}
			continue
		}
		if !res.IsError || !strings.Contains(resultText(res), tc.want) {
			t.Fatalf("%s: got %s, want %q", name, resultText(res), tc.want)
		}
		if f.createdRequest != nil {
			t.Fatalf("%s: nothing may be created", name)
		}
	}
}
