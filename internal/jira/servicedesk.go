package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// serviceDeskAPI is the Jira Service Management REST root. Unlike the core
// API it has no version in the path and is the same on Cloud and Data Center.
const serviceDeskAPI = "/rest/servicedeskapi"

// serviceDeskPageSize is the page size asked of servicedeskapi list calls.
const serviceDeskPageSize = 50

// eachServiceDeskPage walks a paged servicedeskapi list, handing each page's
// values to visit until visit returns true or the list ends. An empty page
// also ends the walk, so a server that never sets isLastPage cannot loop
// forever.
func eachServiceDeskPage[T any](ctx context.Context, c *RESTClient, op, path string, visit func([]T) bool) error {
	for start := 0; ; {
		q := url.Values{}
		q.Set("start", strconv.Itoa(start))
		q.Set("limit", strconv.Itoa(serviceDeskPageSize))
		data, err := c.do(ctx, op, http.MethodGet, serviceDeskAPI+path, q, nil)
		if err != nil {
			return err
		}
		var page struct {
			Values     []T  `json:"values"`
			IsLastPage bool `json:"isLastPage"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return fmt.Errorf("%s: decoding response: %w", op, err)
		}
		if visit(page.Values) || page.IsLastPage || len(page.Values) == 0 {
			return nil
		}
		start += len(page.Values)
	}
}

// ServiceDeskFor implements Client. It pages through the desks the caller can
// see and matches the project key, so no desk or portal id is assumed. A 404
// means Jira Service Management is not installed, which is the same answer as
// "this project is not a service desk".
func (c *RESTClient) ServiceDeskFor(ctx context.Context, projectKey string) (*ServiceDesk, error) {
	var found *ServiceDesk
	err := eachServiceDeskPage(ctx, c, "list service desks", "/servicedesk", func(desks []ServiceDesk) bool {
		for i := range desks {
			if desks[i].ProjectKey == projectKey {
				found = &desks[i]
				return true
			}
		}
		return false
	})
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	return found, err
}

// RequestTypes implements Client.
func (c *RESTClient) RequestTypes(ctx context.Context, serviceDeskID string) ([]RequestType, error) {
	var all []RequestType
	path := "/servicedesk/" + url.PathEscape(serviceDeskID) + "/requesttype"
	err := eachServiceDeskPage(ctx, c, "list request types", path, func(page []RequestType) bool {
		all = append(all, page...)
		return false
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// RequestTypeForm implements Client. The answer is not paged.
func (c *RESTClient) RequestTypeForm(ctx context.Context, serviceDeskID, requestTypeID string) (*RequestTypeForm, error) {
	path := serviceDeskAPI + "/servicedesk/" + url.PathEscape(serviceDeskID) +
		"/requesttype/" + url.PathEscape(requestTypeID) + "/field"
	data, err := c.do(ctx, "get request type fields", http.MethodGet, path, nil, nil)
	if err != nil {
		return nil, err
	}
	var form RequestTypeForm
	if err := json.Unmarshal(data, &form); err != nil {
		return nil, fmt.Errorf("decoding request type fields: %w", err)
	}
	return &form, nil
}

// CreateRequest implements Client. The body is the same on Cloud and Data
// Center. Summary and description are set after the other fields, so a
// field map cannot replace them.
// See https://developer.atlassian.com/cloud/jira/service-desk/rest/api-group-request/#api-rest-servicedeskapi-request-post
// and https://docs.atlassian.com/jira-servicedesk/REST/5.12.0/ (createCustomerRequest).
func (c *RESTClient) CreateRequest(ctx context.Context, in CreateRequestInput) (*CreatedRequest, error) {
	values := make(map[string]any, len(in.Fields)+2)
	for k, v := range in.Fields {
		values[k] = v
	}
	values["summary"] = in.Summary
	if in.Description != "" {
		values["description"] = in.Description
	} else {
		delete(values, "description")
	}
	body := map[string]any{
		"serviceDeskId":      in.ServiceDeskID,
		"requestTypeId":      in.RequestTypeID,
		"requestFieldValues": values,
	}
	if in.OnBehalfOf != "" {
		body["raiseOnBehalfOf"] = in.OnBehalfOf
	}
	data, err := c.do(ctx, "create request", http.MethodPost, serviceDeskAPI+"/request", nil, body)
	if err != nil {
		return nil, err
	}
	var resp struct {
		IssueID  string `json:"issueId"`
		IssueKey string `json:"issueKey"`
		Links    struct {
			Web string `json:"web"`
		} `json:"_links"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("decoding created request: %w", err)
	}
	if resp.IssueKey == "" {
		return nil, fmt.Errorf("create request: Jira answered without an issue key")
	}
	url := resp.Links.Web
	if url == "" {
		url = c.browseURL(resp.IssueKey)
	}
	return &CreatedRequest{IssueID: resp.IssueID, IssueKey: resp.IssueKey, URL: url}, nil
}
