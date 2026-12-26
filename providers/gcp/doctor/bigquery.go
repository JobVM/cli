// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/insights"
	"github.com/jobvm/cli/internal/pages"
)

const (
	defaultBQWait         = 30 * time.Second
	defaultBQPollInterval = time.Second
	defaultBQMaxPolls     = 20
	defaultBQMaxPages     = 200
	defaultBQCancelWait   = 10 * time.Second
)

// BigQueryClient implements insights.BigQuery using the BigQuery REST
// API v2 through API. All queries are read-only.
type BigQueryClient struct {
	API            API
	BaseURL        string        // empty: bigqueryAPI
	MaxBytesBilled int64         // 0: query limit or insights.DefaultMaxBytesBilled
	Wait           time.Duration // per-call timeoutMs; 0: 30 s
	PollInterval   time.Duration // delay between incomplete polls; 0: 1 s
	MaxPolls       int           // 0: 20
	MaxPages       int           // 0: 200
}

var _ insights.BigQuery = (*BigQueryClient)(nil)

// NewBigQueryClient creates a BigQueryClient backed by NewHTTPAPI
// (Application Default Credentials, or gcloud auth print-access-token).
func NewBigQueryClient(ctx context.Context, project string) (*BigQueryClient, error) {
	api, err := NewHTTPAPI(ctx, project)
	if err != nil {
		return nil, err
	}
	return &BigQueryClient{API: api}, nil
}

type bqJobRef struct {
	ProjectID string `json:"projectId"`
	JobID     string `json:"jobId"`
	Location  string `json:"location"`
}

type bqAPIError struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type bqQueryResp struct {
	JobComplete         bool         `json:"jobComplete"`
	PageToken           string       `json:"pageToken"`
	TotalBytesProcessed string       `json:"totalBytesProcessed"`
	JobReference        bqJobRef     `json:"jobReference"`
	Errors              []bqAPIError `json:"errors"`
	Schema              struct {
		Fields []struct {
			Name string `json:"name"`
		} `json:"fields"`
	} `json:"schema"`
	Rows []struct {
		F []struct {
			V any `json:"v"`
		} `json:"f"`
	} `json:"rows"`
}

// Query implements insights.BigQuery.
func (c *BigQueryClient) Query(ctx context.Context, project string, q insights.Query) (insights.Result, error) {
	if c.API == nil {
		return insights.Result{}, errors.New("bigquery: no API client")
	}
	if project == "" {
		return insights.Result{}, errors.New("bigquery: project is required")
	}
	if strings.TrimSpace(q.SQL) == "" {
		return insights.Result{}, errors.New("bigquery: SQL is required")
	}
	base := c.BaseURL
	if base == "" {
		base = bigqueryAPI
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	maxBilled := q.MaxBytesBilled
	if maxBilled <= 0 {
		maxBilled = c.MaxBytesBilled
	}
	if maxBilled <= 0 {
		maxBilled = insights.DefaultMaxBytesBilled
	}
	wait := c.Wait
	if wait <= 0 {
		wait = defaultBQWait
	}
	pollInterval := c.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultBQPollInterval
	}
	maxPolls := c.MaxPolls
	if maxPolls <= 0 {
		maxPolls = defaultBQMaxPolls
	}
	maxPages := c.MaxPages
	if maxPages <= 0 {
		maxPages = defaultBQMaxPages
	}

	labels := map[string]string{"jobvm": "cli-insights"}
	if lv := bqLabelValue(q.Name); lv != "" {
		labels["jobvm-query"] = lv
	}
	body := map[string]any{
		"query":              q.SQL,
		"useLegacySql":       false,
		"useQueryCache":      true,
		"timeoutMs":          wait.Milliseconds(),
		"parameterMode":      "NAMED",
		"maximumBytesBilled": strconv.FormatInt(maxBilled, 10),
		"formatOptions":      map[string]bool{"useInt64Timestamp": true},
		"labels":             labels,
	}
	if len(q.Params) > 0 {
		params := make([]map[string]any, len(q.Params))
		for i, p := range q.Params {
			params[i] = map[string]any{
				"name":           p.Name,
				"parameterType":  map[string]string{"type": p.Type},
				"parameterValue": map[string]string{"value": p.Value},
			}
		}
		body["queryParameters"] = params
	}

	var resp bqQueryResp
	startURL := base + "projects/" + url.PathEscape(project) + "/queries"
	if err := c.API.Post(ctx, startURL, body, &resp); err != nil {
		return insights.Result{}, fmt.Errorf("bigquery: %w", err)
	}
	ref := resp.JobReference
	if ref.ProjectID == "" {
		ref.ProjectID = project
	}
	complete := false
	defer func() {
		if !complete && ref.JobID != "" {
			c.cancel(ctx, base, ref)
		}
	}()

	var fields []string
	var res insights.Result
	polls, list := 0, pages.Guard{Most: maxPages}
	for {
		if len(resp.Errors) > 0 {
			return insights.Result{}, fmt.Errorf("bigquery: %s: %s", resp.Errors[0].Reason, firstLine(resp.Errors[0].Message))
		}
		if len(resp.Schema.Fields) > 0 {
			fields = make([]string, len(resp.Schema.Fields))
			for i, f := range resp.Schema.Fields {
				fields[i] = f.Name
			}
		}
		if n, err := strconv.ParseInt(resp.TotalBytesProcessed, 10, 64); err == nil {
			res.BytesProcessed = n
		}
		if resp.JobComplete {
			complete = true
			for _, r := range resp.Rows {
				row := make(insights.Row, len(r.F))
				for i, cell := range r.F {
					if i >= len(fields) {
						break
					}
					switch v := cell.V.(type) {
					case string:
						row[fields[i]] = v
					case nil:
					default:
						return insights.Result{}, fmt.Errorf("bigquery: column %s: unsupported value type %T", fields[i], v)
					}
				}
				res.Rows = append(res.Rows, row)
			}
			if resp.PageToken == "" {
				break
			}
			if err := list.Next(resp.PageToken); err != nil {
				return insights.Result{}, fmt.Errorf("bigquery: results: %w", err)
			}
		} else {
			if ref.JobID == "" {
				return insights.Result{}, errors.New("bigquery: incomplete job returned no job ID")
			}
			if polls++; polls >= maxPolls {
				return insights.Result{}, fmt.Errorf("bigquery: job %s is not complete after %d polls", ref.JobID, polls)
			}
			select {
			case <-ctx.Done():
				return insights.Result{}, ctx.Err()
			case <-time.After(pollInterval):
			}
		}

		vals := url.Values{}
		vals.Set("timeoutMs", strconv.FormatInt(wait.Milliseconds(), 10))
		vals.Set("formatOptions.useInt64Timestamp", "true")
		if ref.Location != "" {
			vals.Set("location", ref.Location)
		}
		if resp.JobComplete && resp.PageToken != "" {
			vals.Set("pageToken", resp.PageToken)
		}
		pollURL := base + "projects/" + url.PathEscape(ref.ProjectID) + "/queries/" + url.PathEscape(ref.JobID) + "?" + vals.Encode()
		resp = bqQueryResp{JobReference: ref}
		if err := c.API.Get(ctx, pollURL, &resp); err != nil {
			return insights.Result{}, fmt.Errorf("bigquery: results: %w", err)
		}
		if resp.JobReference.JobID != "" {
			ref = resp.JobReference
			if ref.ProjectID == "" {
				ref.ProjectID = project
			}
		}
	}

	if ref.JobID != "" {
		billed, err := c.bytesBilled(ctx, base, ref)
		if err != nil {
			return insights.Result{}, err
		}
		res.BytesBilled = billed
	}
	return res, nil
}

func (c *BigQueryClient) bytesBilled(ctx context.Context, base string, ref bqJobRef) (int64, error) {
	u := base + "projects/" + url.PathEscape(ref.ProjectID) + "/jobs/" + url.PathEscape(ref.JobID)
	if ref.Location != "" {
		u += "?location=" + url.QueryEscape(ref.Location)
	}
	var out struct {
		Statistics struct {
			Query struct {
				TotalBytesBilled string `json:"totalBytesBilled"`
			} `json:"query"`
		} `json:"statistics"`
	}
	if err := c.API.Get(ctx, u, &out); err != nil {
		return 0, fmt.Errorf("bigquery: job stats: %w", err)
	}
	n, _ := strconv.ParseInt(out.Statistics.Query.TotalBytesBilled, 10, 64)
	return n, nil
}

func (c *BigQueryClient) cancel(ctx context.Context, base string, ref bqJobRef) {
	cctx, stop := context.WithTimeout(context.WithoutCancel(ctx), defaultBQCancelWait)
	defer stop()
	u := base + "projects/" + url.PathEscape(ref.ProjectID) + "/jobs/" + url.PathEscape(ref.JobID) + "/cancel"
	if ref.Location != "" {
		u += "?location=" + url.QueryEscape(ref.Location)
	}
	_ = c.API.Post(cctx, u, nil, nil)
}

func bqLabelValue(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			if r == '_' {
				r = '-'
			}
			b.WriteRune(r)
		}
		if b.Len() >= 63 {
			break
		}
	}
	return b.String()
}
