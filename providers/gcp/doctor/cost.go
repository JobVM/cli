// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The GCP cost sources of "jobvm cost": the "cost: job estimate" lines of
// the controller in Cloud Logging, and the real cost from the Cloud Billing
// export in BigQuery. All calls are read-only (a BigQuery query job only
// reads the table).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/provider"
)

const bigqueryAPI = "https://bigquery.googleapis.com/bigquery/v2/"

func init() {
	provider.RegisterCost("gcp", func(ctx context.Context, project string) (provider.CostSource, error) {
		api, err := NewHTTPAPI(ctx, project)
		if err != nil {
			return nil, err
		}
		return &CostSource{API: api}, nil
	})
}

// MaxCostLines limits the log lines that one report reads.
const MaxCostLines = 100000

// CostSource implements provider.CostSource and provider.BillingSource.
type CostSource struct {
	API API
	// Origin, when it is not nil, gives the origin of the lines in place of
	// CostQuery.EventOrigin. It can still run: the read does not wait for it.
	Origin func() Origin

	max  int       // 0: MaxCostLines
	from time.Time // see DataFrom
}

// DataFrom implements provider.PartCostSource.
func (c *CostSource) DataFrom() time.Time { return c.from }

var (
	_ provider.CostSource     = (*CostSource)(nil)
	_ provider.BillingSource  = (*CostSource)(nil)
	_ provider.RealCostSource = (*CostSource)(nil)
	_ provider.PartCostSource = (*CostSource)(nil)
)

// CostFilter is the Cloud Logging filter for the cost lines of an install.
// The cleanup and janitor tasks write the lines: on the controller
// service, or on the tasks service (Terraform tasks_service = true).
func CostFilter(q provider.CostQuery) string {
	name := q.Name
	if name == "" {
		name = "jobvm"
	}
	f := fmt.Sprintf(`resource.type="cloud_run_revision" AND resource.labels.service_name=(%q OR %q) AND jsonPayload.message=%q AND timestamp>=%q`,
		name+"-controller", name+"-tasks", cost.LogMessage, q.Since.UTC().Format(time.RFC3339)) +
		q.EventOrigin
	if q.Repo != "" {
		// ":" is a case-insensitive "has" match; the report filters exactly.
		// repo is the repository that the VM was made for, ran_repo the one
		// of the job that ran.
		f += fmt.Sprintf(` AND (jsonPayload.repo:%q OR jsonPayload.ran_repo:%q)`, q.Repo, q.Repo)
	}
	return f
}

// Estimates implements provider.CostSource.
func (c *CostSource) Estimates(ctx context.Context, q provider.CostQuery) ([]provider.CostRecord, error) {
	// A busy install has 2,000 lines in one day: the calls of one period
	// run at the same time.
	var out []provider.CostRecord
	parse := func(at time.Time, f map[string]any) func() error {
		rec, ok := cost.FromFields(at, f)
		if !ok {
			return nil
		}
		return func() error {
			out = append(out, rec)
			return nil
		}
	}
	var err error
	cut, most := false, cmp.Or(c.max, MaxCostLines)
	if c.Origin == nil {
		err = readTogether(ctx, c.API, q.Project, CostFilter(q), q.Since, most, nil, "reads cost lines", parse)
		cut = len(out) >= most
	} else {
		cut, err = readShared(ctx, c.API, q.Project, func(o Origin) string {
			q.EventOrigin = o.Clause()
			return CostFilter(q)
		}, c.Origin, q.Since, most, "reads cost lines", parse)
	}
	if err != nil {
		return nil, fmt.Errorf("read cost lines from Cloud Logging: %w", err)
	}
	if c.from = (time.Time{}); cut && len(out) > 0 {
		c.from = out[len(out)-1].Time
	}
	return out, nil
}

// ReadCostLines calls fn for each cost line of the install from since to
// before until, at most max: the newest first, or the oldest first. With an
// error, fn already got the lines without a hole. The console keeps the sums
// of these lines (internal/console/coststore.go).
func ReadCostLines(ctx context.Context, api API, q provider.CostQuery, until time.Time, newest bool, max int, fn func(provider.CostRecord) error) error {
	order := "timestamp asc"
	if newest {
		order = "timestamp desc"
	}
	// CostFilter has full seconds. A border between two reads can be any time.
	filter := CostFilter(q) + fmt.Sprintf(` AND timestamp>=%q AND timestamp<%q`, q.Since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano))
	return readLogsOrder(bulkLogs(ctx), api, q.Project, filter, order, max, 1000, func(es []LogEntry) error {
		for _, r := range ParseCostEntries(es) {
			if err := fn(r); err != nil {
				return err
			}
		}
		return nil
	})
}

// maxJobCostLines limits the cost lines of one job: one for each VM.
const maxJobCostLines = 50

// ReadJobCost reads the cost lines of one job from q.Since to until. Cloud
// Logging has no index for the job ID: a short time makes the read fast.
// The result also has the lines of the VM vm (empty: not known) under another
// job: a line of an older controller names the job that the VM was made for.
func ReadJobCost(ctx context.Context, api API, q provider.CostQuery, until time.Time, jobID, vm string) ([]provider.CostRecord, error) {
	filter := CostFilter(q) + fmt.Sprintf(` AND timestamp<=%q AND (jsonPayload.job=%q OR jsonPayload.ran_job=%q`, until.UTC().Format(time.RFC3339), jobID, jobID)
	if vm != "" {
		filter += fmt.Sprintf(` OR jsonPayload.vm=%q`, vm)
	}
	filter += ")"
	es, err := ReadLogs(ctx, api, q.Project, filter, maxJobCostLines)
	if err != nil {
		return nil, fmt.Errorf("read the cost lines of a job from Cloud Logging: %w", err)
	}
	return ParseCostEntries(es), nil
}

// ParseCostEntries turns log entries into cost records. Entries that are
// not cost lines are left out.
func ParseCostEntries(es []LogEntry) []provider.CostRecord {
	var out []provider.CostRecord
	for _, e := range es {
		if e.JSONPayload == nil {
			continue
		}
		if r, ok := cost.FromFields(e.Timestamp, e.JSONPayload); ok {
			out = append(out, r)
		}
	}
	return out
}

var tableRe = regexp.MustCompile(`^[a-z0-9:.-]+\.[A-Za-z0-9_]+\.[A-Za-z0-9_]+$`)

// BillingSQL is the query for the real cost by day, repository and
// workflow (VM labels) of one install. @since is a TIMESTAMP parameter.
// A VM without the label jobvm-install belongs to the default install
// (provider.InstallOf).
func BillingSQL(table, install string) string {
	label := func(k string) string {
		return fmt.Sprintf("IFNULL((SELECT value FROM UNNEST(labels) WHERE key = '%s'), '')", k)
	}
	// provider.InstallID gives only [a-z0-9-]: safe in the SQL text.
	id := provider.InstallID(install)
	installs := fmt.Sprintf("'%s'", id)
	if id == provider.DefaultInstall {
		installs = fmt.Sprintf("'', '%s'", id)
	}
	return fmt.Sprintf(`SELECT
  FORMAT_DATE('%%F', DATE(usage_start_time)) AS day,
  CONCAT(%s, '/', %s) AS repo,
  %s AS workflow,
  SUM(cost) + SUM(IFNULL((SELECT SUM(c.amount) FROM UNNEST(credits) c), 0)) AS net_cost,
  ANY_VALUE(currency) AS currency
FROM `+"`%s`"+`
WHERE usage_start_time >= @since
  AND EXISTS (SELECT 1 FROM UNNEST(labels) WHERE key = 'jobvm' AND value = 'runner')
  AND %s IN (%s)
GROUP BY day, repo, workflow
ORDER BY day, repo, workflow`, label("jobvm-owner"), label("jobvm-repo"), label("jobvm-workflow"), table,
		label(provider.LabelInstall), installs)
}

// installFilter is the SQL list of the install label values of an
// install. A VM without the label belongs to the default install.
func installFilter(install string) string {
	// provider.InstallID gives only [a-z0-9-]: safe in the SQL text.
	id := provider.InstallID(install)
	if id == provider.DefaultInstall {
		return fmt.Sprintf("'', '%s'", id)
	}
	return fmt.Sprintf("'%s'", id)
}

// RealSQL is the query for the real cost per job from the view of
// terraform/cost_view.tf (columns: see terraform/job_cost_view.sql).
// @since is a TIMESTAMP parameter. The filter on export_partition (the
// ingestion partition of the export table: the export day) limits the
// scan; a row exported before @since has no usage after @since.
func RealSQL(view, install string) string {
	return fmt.Sprintf(`SELECT
  job_id,
  ANY_VALUE(repo) AS repo,
  ANY_VALUE(workflow) AS workflow,
  MIN(usage_start) AS usage_start,
  MAX(usage_end) AS usage_end,
  SUM(net_cost_usd) AS usd,
  SUM(net_cost) AS net,
  ANY_VALUE(currency) AS currency,
  MAX(export_time) AS last_export
FROM `+"`%s`"+`
WHERE export_partition >= @since
  AND usage_start >= @since
  AND install IN (%s)
GROUP BY job_id, IF(job_id = '', CONCAT(repo, ' ', workflow), '')
ORDER BY usd DESC`, view, installFilter(install))
}

// RealCosts implements provider.RealCostSource: one BigQuery query on the
// view of the real cost per job.
func (c *CostSource) RealCosts(ctx context.Context, q provider.CostQuery) ([]provider.RealCost, error) {
	if !tableRe.MatchString(q.BillingView) {
		return nil, fmt.Errorf("billing view %q: want project.dataset.view", q.BillingView)
	}
	rows, err := c.query(ctx, q.Project, RealSQL(q.BillingView, q.Name), q.Since)
	if err != nil {
		return nil, fmt.Errorf("real cost query: %w", err)
	}
	var out []provider.RealCost
	for _, f := range rows {
		if len(f) < 9 {
			continue
		}
		r := provider.RealCost{Job: str(f[0]), Repo: str(f[1]), Workflow: str(f[2]), Start: bqTime(f[3]), End: bqTime(f[4]),
			USD: num64(f[5]), Net: num64(f[6]), Currency: str(f[7]), LastExport: bqTime(f[8])}
		if r.Repo == "/" {
			r.Repo = ""
		}
		out = append(out, r)
	}
	return out, nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func num64(v any) float64 {
	f, err := strconv.ParseFloat(str(v), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// bqTime reads a BigQuery TIMESTAMP cell: seconds since the epoch as a
// decimal string ("1.7637696E9" or "1763769600.123456").
func bqTime(v any) time.Time {
	f, err := strconv.ParseFloat(str(v), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f >= float64(math.MaxInt64/2) {
		return time.Time{}
	}
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(frac*1e9)).UTC()
}

type bqResponse struct {
	JobComplete  bool   `json:"jobComplete"`
	PageToken    string `json:"pageToken"`
	JobReference struct {
		ProjectID string `json:"projectId"`
		JobID     string `json:"jobId"`
		Location  string `json:"location"`
	} `json:"jobReference"`
	Rows []struct {
		F []struct {
			V any `json:"v"`
		} `json:"f"`
	} `json:"rows"`
}

// Billing implements provider.BillingSource. The repository filter
// compares label values (lowercase, other characters as "_").
func (c *CostSource) Billing(ctx context.Context, q provider.CostQuery) ([]provider.BillingRow, error) {
	if !tableRe.MatchString(q.BillingTable) {
		return nil, fmt.Errorf("--billing-table %q: want project.dataset.table", q.BillingTable)
	}
	rows, err := c.query(ctx, q.Project, BillingSQL(q.BillingTable, q.Name), q.Since)
	if err != nil {
		return nil, fmt.Errorf("billing query: %w", err)
	}
	var out []provider.BillingRow
	for _, f := range rows {
		if len(f) < 5 {
			continue
		}
		row := provider.BillingRow{Day: str(f[0]), Repo: str(f[1]), Workflow: str(f[2]), USD: num64(f[3]), Currency: str(f[4])}
		if row.Repo == "/" {
			row.Repo = ""
		}
		out = append(out, row)
	}
	return out, nil
}

// query runs one BigQuery query with the TIMESTAMP parameter @since and
// returns the cells of all rows. It reads all result pages.
func (c *CostSource) query(ctx context.Context, project, sql string, since time.Time) ([][]any, error) {
	body := map[string]any{
		"query":         sql,
		"useLegacySql":  false,
		"timeoutMs":     60000,
		"parameterMode": "NAMED",
		"queryParameters": []any{map[string]any{
			"name":           "since",
			"parameterType":  map[string]string{"type": "TIMESTAMP"},
			"parameterValue": map[string]string{"value": since.UTC().Format("2006-01-02 15:04:05")},
		}},
	}
	var resp bqResponse
	if err := c.API.Post(ctx, bigqueryAPI+"projects/"+url.PathEscape(project)+"/queries", body, &resp); err != nil {
		return nil, err
	}
	var out [][]any
	polls := 0
	list := pages.Guard{Most: 200}
	for {
		if resp.JobComplete {
			for _, r := range resp.Rows {
				cells := make([]any, len(r.F))
				for i, x := range r.F {
					cells[i] = x.V
				}
				out = append(out, cells)
			}
			if err := list.Next(resp.PageToken); err != nil {
				return nil, fmt.Errorf("results: %w", err)
			}
			if resp.PageToken == "" {
				break
			}
		} else if polls++; polls > 200 {
			return nil, errors.New("results: the query does not end")
		}
		if !resp.JobComplete {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		ref := resp.JobReference
		u := fmt.Sprintf("%sprojects/%s/queries/%s?timeoutMs=60000", bigqueryAPI, url.PathEscape(ref.ProjectID), url.PathEscape(ref.JobID))
		if ref.Location != "" {
			u += "&location=" + url.QueryEscape(ref.Location)
		}
		if resp.JobComplete && resp.PageToken != "" {
			u += "&pageToken=" + url.QueryEscape(resp.PageToken)
		}
		resp = bqResponse{JobReference: ref}
		if err := c.API.Get(ctx, u, &resp); err != nil {
			return nil, fmt.Errorf("results: %w", err)
		}
		if resp.JobReference.JobID == "" {
			resp.JobReference = ref
		}
	}
	return out, nil
}

// billingTables are the table name prefixes of the Cloud Billing export,
// the detailed (resource) table first.
var billingTables = []string{"gcp_billing_export_resource_v1_", "gcp_billing_export_v1_"}

// billingExport checks the BigQuery dataset of the billing export
// (Terraform billing_export_dataset, env JOBVM_BILLING_DATASET). The
// export itself is a setting of the billing account, not of Terraform.
func (c *Checker) billingExport(ctx context.Context) provider.Result {
	ds := c.F.Get("JOBVM_BILLING_DATASET", "")
	if ds == "" {
		if c.F.Service == nil {
			return skip("controller env unknown")
		}
		return skip("no billing export dataset (Terraform billing_export_dataset is empty); jobvm cost uses the estimates only")
	}
	project, dataset := c.F.Project, ds
	if p, d, ok := strings.Cut(ds, "."); ok {
		project, dataset = p, d
	}
	// billing_export_table can name a table in another dataset, often of
	// a shared admin project (env JOBVM_BILLING_TABLE, project.dataset.table).
	if full := c.F.Get("JOBVM_BILLING_TABLE", ""); tableRe.MatchString(full) &&
		!strings.HasPrefix(full, project+"."+dataset+".") {
		return c.billingExportTable(ctx, full)
	}
	base := bigqueryAPI + "projects/" + url.PathEscape(project) + "/datasets/" + url.PathEscape(dataset)
	var meta struct {
		Location string `json:"location"`
	}
	if err := c.API.Get(ctx, base, &meta); err != nil {
		if IsNotFound(err) {
			return fail("terraform apply (billing_export_dataset)", "BigQuery dataset %s.%s not found", project, dataset)
		}
		return c.apiErr("get dataset", err)
	}
	var tables struct {
		Tables []struct {
			TableReference struct {
				TableID string `json:"tableId"`
			} `json:"tableReference"`
		} `json:"tables"`
	}
	if err := c.API.Get(ctx, base+"/tables?maxResults=1000", &tables); err != nil {
		return c.apiErr("list tables", err)
	}
	found := ""
	for _, prefix := range billingTables {
		for _, t := range tables.Tables {
			if found == "" && strings.HasPrefix(t.TableReference.TableID, prefix) {
				found = t.TableReference.TableID
			}
		}
	}
	if found == "" {
		return warn(fmt.Sprintf("Cloud Console > Billing > Billing export > BigQuery export > Detailed usage cost: Edit settings, project %s, dataset %s. Only a billing account admin can do this. The first data comes after some hours.", project, dataset),
			"dataset %s.%s has no billing export table: the export is not on in the billing account", project, dataset)
	}
	r := pass("billing export table %s.%s.%s", project, dataset, found)
	r.Details = append(r.Details, fmt.Sprintf("jobvm cost --project %s --billing-table %s.%s.%s", c.F.Project, project, dataset, found))
	if c.F.Get("JOBVM_BILLING_VIEW", "") == "" && strings.HasPrefix(found, billingTables[0]) {
		r.Details = append(r.Details, fmt.Sprintf("set billing_export_table = %q for the view of the real cost per job (jobvm cost --real)", found))
	}
	if !strings.HasPrefix(found, billingTables[0]) {
		r.Details = append(r.Details, "this is the standard export; the detailed (resource) export gives the cost per VM")
	}
	if meta.Location != "" {
		r.Details = append(r.Details, "dataset location "+meta.Location)
	}
	return r
}

// billingExportTable checks an export table in another dataset
// (Terraform billing_export_table = PROJECT.DATASET.TABLE). The caller
// of the doctor can have no read access to that dataset: with
// billing_export_access = authorized_view, only the view needs it.
func (c *Checker) billingExportTable(ctx context.Context, full string) provider.Result {
	i := strings.LastIndex(full, ".")
	j := strings.LastIndex(full[:i], ".")
	project, dataset, table := full[:j], full[j+1:i], full[i+1:]
	var meta struct {
		Type     string `json:"type"`
		Location string `json:"location"`
	}
	u := bigqueryAPI + "projects/" + url.PathEscape(project) + "/datasets/" + url.PathEscape(dataset) + "/tables/" + url.PathEscape(table)
	if err := c.API.Get(ctx, u, &meta); err != nil {
		if IsNotFound(err) {
			return fail("set billing_export_table to the table of the export (PROJECT.DATASET.TABLE), then terraform apply", "billing export table %s not found", full)
		}
		if IsDenied(err) {
			r := pass("billing export table %s (in another project; Terraform billing_export_table)", full)
			r.Details = append(r.Details, "no read access to the table for this caller; the check did not read it")
			return r
		}
		return c.apiErr("get table", err)
	}
	r := pass("billing export table %s (in another project; Terraform billing_export_table)", full)
	if meta.Type != "" {
		r.Details = append(r.Details, "table type "+meta.Type)
	}
	if meta.Location != "" {
		r.Details = append(r.Details, "location "+meta.Location+"; billing_export_location must be the same location")
	}
	return r
}
