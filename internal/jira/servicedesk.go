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

// ServiceDeskFor implements Client. It pages through the desks the caller can
// see and matches the project key, so no desk or portal id is assumed. A 404
// means Jira Service Management is not installed, which is the same answer as
// "this project is not a service desk".
func (c *RESTClient) ServiceDeskFor(ctx context.Context, projectKey string) (*ServiceDesk, error) {
	for start := 0; ; {
		q := url.Values{}
		q.Set("start", strconv.Itoa(start))
		q.Set("limit", strconv.Itoa(serviceDeskPageSize))
		data, err := c.do(ctx, "list service desks", http.MethodGet, serviceDeskAPI+"/servicedesk", q, nil)
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
				return nil, nil
			}
			return nil, err
		}
		var page struct {
			Values     []ServiceDesk `json:"values"`
			IsLastPage bool          `json:"isLastPage"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, fmt.Errorf("decoding service desks: %w", err)
		}
		for i := range page.Values {
			if page.Values[i].ProjectKey == projectKey {
				return &page.Values[i], nil
			}
		}
		// An empty page also ends the walk, so a server that never sets
		// isLastPage cannot loop forever.
		if page.IsLastPage || len(page.Values) == 0 {
			return nil, nil
		}
		start += len(page.Values)
	}
}
