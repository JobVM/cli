// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/quotaname"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// quotaAPI reads quotas and sends quota requests.
type quotaAPI interface {
	gcpdoctor.API
	gcpdoctor.Patcher
}

// Tests replace these.
var (
	newQuotaAPI = func(ctx context.Context, project string) (quotaAPI, error) {
		return gcpdoctor.NewHTTPAPI(ctx, project)
	}
	gcloudAccount = func(ctx context.Context) string {
		out, err := exec.CommandContext(ctx, "gcloud", "config", "get-value", "account").Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	quotaNow = time.Now
)

const quotaUsage = `jobvm quota: Compute Engine quotas for a JobVM install (gcp)

  jobvm quota plan     the quota need, the limits, and the gcloud commands
  jobvm quota request  ask Google for the missing quota (asks you first)
  jobvm quota status   the state of the requests (pending, granted, denied)

"plan" and "status" only read. "request" writes quota preferences with
your own credentials, and only after you agree (or with --yes).
`

func quotaCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, quotaUsage)
		if len(args) == 0 {
			return 2, nil
		}
		return 0, nil
	}
	switch args[0] {
	case "plan", "check":
		return quotaPlan(ctx, args[1:], out, false)
	case "request":
		return quotaPlan(ctx, args[1:], out, true)
	case "status":
		return quotaStatus(ctx, args[1:], out)
	}
	return 2, fmt.Errorf("quota: unknown command %q (plan, request, status)", args[0])
}

// quotaFlags are the flags of "plan" and "request".
type quotaFlags struct {
	common
	maxVMs, vmCPUs, diskGB int
	families, catalogFile  string
	controllerRegion       string
	overflowRegions        string
	egress                 string
	asJSON                 bool
	// request only
	yes, dryRun   bool
	send          bool
	email, only   string
	justification string
}

func (q *quotaFlags) bind(fs *flag.FlagSet, request bool) {
	q.common.bindInstall(fs)
	fs.IntVar(&q.maxVMs, "max-vms", 10, "planned peak of concurrent jobs without an own fleet limit")
	fs.IntVar(&q.vmCPUs, "vm-cpus", 2, "vCPUs of the default job")
	fs.IntVar(&q.diskGB, "vm-disk-gb", 0, "boot disk GB of the default job (default: the label default)")
	fs.StringVar(&q.families, "families", "", "families of the default jobs, for example n2d,c4a (default: the launcher default per arch)")
	fs.StringVar(&q.catalogFile, "catalog", "", "catalog JSON file to plan for (default: JOBVM_CATALOG of the controller)")
	fs.StringVar(&q.controllerRegion, "controller-region", "", "region of the JobVM controller (default: --region); the plan reads the install settings from it")
	fs.StringVar(&q.overflowRegions, "overflow-regions", "", docsurl.Links("overflow regions to plan for, comma-separated, or \"none\" (default: JOBVM_OVERFLOW_REGIONS of the controller); docs/multi-region.md"))
	fs.StringVar(&q.egress, "egress", "", "egress mode to plan for: external_ip, nat, proxy, managed_proxy, self_nat, existing (default: the controller setting)")
	fs.BoolVar(&q.asJSON, "json", false, "print JSON (plan only)")
	if request {
		fs.BoolVar(&q.yes, "yes", false, "do not ask; send the requests (automation)")
		fs.BoolVar(&q.dryRun, "dry-run", false, "send the requests with validateOnly=true: Google checks them and changes nothing; prints each API call")
		fs.BoolVar(&q.send, "send", false, "send the requests after you type yes (the default without --dry-run; it makes the intent clear in scripts and docs)")
		fs.StringVar(&q.email, "email", "", "contact e-mail for Google about the request; Google requires one for an increase (default: ask; with --yes: required)")
		fs.StringVar(&q.only, "only", "", "request only these quota IDs (comma-separated)")
		fs.StringVar(&q.justification, "justification", "", "your own justification text (default: a JobVM text with the numbers)")
	}
}

// regionReport is the quota report of one overflow region.
type regionReport struct {
	Region string
	Rep    *gcpdoctor.QuotaReport
}

// quotaReport discovers the install and computes the report of the home
// region and of each overflow region. An overflow region gets the same
// need as the home region: the worst case is that the whole peak moves.
func quotaReport(ctx context.Context, api gcpdoctor.API, q quotaFlags) (*gcpdoctor.QuotaReport, []regionReport, error) {
	cr := q.controllerRegion
	if cr == "" {
		cr = q.region
	}
	// The controller can run in another region than the region of the plan.
	f := gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: q.name, Project: q.project, Region: cr})
	f.Region = q.region
	if q.egress != "" {
		f.Env["JOBVM_EGRESS"] = q.egress
	}
	f.Params = map[string]string{"max-vms": strconv.Itoa(q.maxVMs), "vm-cpus": strconv.Itoa(q.vmCPUs),
		"vm-disk-gb": strconv.Itoa(q.diskGB), "families": q.families}
	if q.catalogFile != "" {
		b, err := os.ReadFile(q.catalogFile)
		if err != nil {
			return nil, nil, err
		}
		f.Env["JOBVM_CATALOG"] = string(b)
	}
	switch q.overflowRegions {
	case "":
	case "none":
		f.Env["JOBVM_OVERFLOW_REGIONS"] = ""
	default:
		f.Env["JOBVM_OVERFLOW_REGIONS"] = q.overflowRegions
	}
	regions := []string{q.region} // the home region first
	for _, r := range f.OverflowRegions() {
		if r != q.region {
			regions = append(regions, r)
		}
	}
	// The regions share the limit of the calls and the global quotas.
	shared := gcpdoctor.ShareReads(api, gcpdoctor.QuotaReadParallel)
	reps := make([]regionReport, len(regions))
	errs := make([]error, len(regions))
	var use gcpdoctor.QuotaUse
	var wg sync.WaitGroup
	wg.Go(func() { use = gcpdoctor.QuotaUseOf(ctx, shared, f) })
	for i, r := range regions {
		wg.Go(func() {
			// The QUOTA_EXCEEDED events are for the whole project: the
			// home report has them.
			reps[i].Region = r
			reps[i].Rep, errs[i] = gcpdoctor.QuotaReportOf(ctx, shared, f.ForRegion(r), quotaNow, i == 0 && f.Service != nil)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil && i > 0 {
			err = fmt.Errorf("overflow region %s: %w", regions[i], err)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	for _, r := range reps {
		r.Rep.SetUse(use, quotaNow())
	}
	return reps[0].Rep, reps[1:], nil
}

func quotaPlan(ctx context.Context, args []string, out io.Writer, request bool) (int, error) {
	name := "plan"
	if request {
		name = "request"
	}
	fs := flag.NewFlagSet("quota "+name, flag.ContinueOnError)
	var q quotaFlags
	q.bind(fs, request)
	if err := parseFlags(fs, args, out, quotaUsage); err != nil {
		return 2, err
	}
	if q.provider != "gcp" {
		return 2, errors.New("quota: only the gcp provider has quotas")
	}
	if err := q.check(); err != nil {
		return 2, err
	}
	if q.yes && q.dryRun {
		return 2, errors.New("--yes and --dry-run: use one")
	}
	if q.send && q.dryRun {
		return 2, errors.New("--send and --dry-run: use one")
	}
	api, err := newQuotaAPI(ctx, q.project)
	if err != nil {
		return 2, err
	}
	pctx, _ := progress.Begin(ctx, "reads the quotas", 0)
	rep, over, err := quotaReport(pctx, api, q)
	if err != nil {
		return 1, err
	}
	reqs := rep.Requests()
	status := rep.Status
	for _, o := range over {
		// A global quota (CPUS-ALL-REGIONS) is in each report: keep one.
		for _, r := range o.Rep.Requests() {
			if !slices.ContainsFunc(reqs, func(x gcpdoctor.QuotaRequest) bool { return x.Key == r.Key }) {
				reqs = append(reqs, r)
			}
		}
		if o.Rep.Status == provider.Fail {
			status = provider.Fail
		}
	}
	if q.only != "" {
		keep := map[string]bool{}
		for _, id := range strings.Split(q.only, ",") {
			keep[strings.TrimSpace(id)] = true
		}
		var sel []gcpdoctor.QuotaRequest
		for _, r := range reqs {
			if keep[r.Key.ID] {
				sel = append(sel, r)
			}
		}
		reqs = sel
	}
	if q.justification != "" {
		for i := range reqs {
			reqs[i].Justification = q.justification
		}
	}
	if !request && q.asJSON {
		return 0, writeQuotaJSON(out, rep, over, reqs, q.project)
	}
	printQuotaPlan(out, rep, over, reqs, q)
	if !request {
		if status == provider.Fail {
			return 1, nil
		}
		return 0, nil
	}
	return sendQuotaRequests(ctx, api, reqs, q, out)
}

func printQuotaPlan(out io.Writer, rep *gcpdoctor.QuotaReport, over []regionReport, reqs []gcpdoctor.QuotaRequest, q quotaFlags) {
	cfg := rep.Need.Config
	fmt.Fprintf(out, "jobvm quota: %s on %s/%s, peak %d concurrent jobs\n", q.name, q.project, q.region, cfg.PeakJobs)
	fmt.Fprintln(out, "Workloads:")
	for _, w := range rep.Need.Workloads {
		vms := fmt.Sprintf("%d VMs", w.VMs)
		if w.Shared {
			vms = "shares the peak"
		}
		line := fmt.Sprintf("  %s: %s, %s", w.Name, strings.Join(w.Types, " > "), vms)
		if w.Err != "" {
			line += ", error: " + w.Err
		}
		fmt.Fprintln(out, line)
	}
	fmt.Fprintln(out, "Quotas:")
	printQuotaLines(out, rep.Lines)
	for _, o := range over {
		fmt.Fprintf(out, "Overflow region %s (status %s; the worst case: the whole peak moves here):\n", o.Region, o.Rep.Status)
		printQuotaLines(out, o.Rep.Lines)
	}
	if rep.InfoErr != nil {
		fmt.Fprintf(out, "Cloud Quotas API: %s\n  Some limits are unknown. Turn the API on: gcloud services enable cloudquotas.googleapis.com --project=%s\n",
			core.Trunc(rep.InfoErr.Error(), 120), q.project)
	}
	if len(rep.Events) > 0 {
		fmt.Fprintf(out, "Launch errors and region= quota waits in the last %s:\n", core.Short(rep.Since))
		for _, e := range rep.Events {
			fmt.Fprintln(out, "  "+quotaname.Text(e.Text(quotaNow())))
		}
	}
	denied := rep.Denied()
	for _, d := range denied {
		fmt.Fprintf(out, "Denied: %s. %s Do not send it again. Another way: %s.\n", d.Pref.Key().Plain(), d.Text(), strings.Join(d.Instead, "; or "))
	}
	if len(reqs) == 0 {
		if len(denied) > 0 {
			fmt.Fprintln(out, "Requests: none, because Google denied them.")
		} else {
			fmt.Fprintln(out, "Requests: none needed.")
		}
		return
	}
	fmt.Fprintln(out, "Requests (the value to ask for, and the command):")
	for _, r := range reqs {
		verb := "new request"
		if r.Existing {
			verb = "update of request " + r.PrefID
		}
		fmt.Fprintf(out, "  %s: %s -> %s %s (%s)\n    %s\n", r.Key.Plain(), fmtNum(r.Current), fmtNum(r.Value), r.Unit, verb, r.Command(q.project, q.email))
	}
	fmt.Fprintln(out, "  Console: "+gcpdoctor.QuotaConsoleURL(q.project)+" (filter by the quota ID)")
	fmt.Fprintln(out, docsurl.Links("  Automated systems evaluate most requests; some go to a human review. Google states no fixed time. See docs/quotas.md."))
}

// printQuotaLines prints the quota table.
func printQuotaLines(out io.Writer, lines []gcpdoctor.QuotaLine) {
	tw := texttable.New(out, 0)
	fmt.Fprintln(tw, "  STATUS\tQUOTA\tNEED\t1 JOB\tLIMIT\tUSED\tNOTE")
	for _, l := range lines {
		per, lim, used := "-", "?", "-"
		if l.PerJob > 0 {
			per = fmtNum(l.PerJob)
		}
		switch {
		case l.Unlimited:
			lim = "none"
		case l.HasLimit:
			lim = fmtNum(l.Limit)
		}
		if l.HasUsage {
			used = fmtNum(l.Usage)
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s %s\t%s\t%s\t%s\t%s\n", l.Status, l.Key.Plain(), fmtNum(l.Peak), l.Unit, per, lim, used, l.Note)
	}
	tw.Flush()
}

func sendQuotaRequests(ctx context.Context, api gcpdoctor.Patcher, reqs []gcpdoctor.QuotaRequest, q quotaFlags, out io.Writer) (int, error) {
	if len(reqs) == 0 {
		fmt.Fprintln(out, "Nothing to request.")
		return 0, nil
	}
	in := bufio.NewReader(stdin)
	email := q.email
	if !q.yes && !q.dryRun && email == "" {
		acct := gcloudAccount(ctx)
		if acct != "" {
			fmt.Fprintf(out, "Contact e-mail for Google about the request [%s]: ", acct)
		} else {
			fmt.Fprint(out, "Contact e-mail for Google about the request: ")
		}
		line, _ := in.ReadString('\n')
		if line = strings.TrimSpace(line); line == "" {
			email = acct
		} else {
			email = line
		}
	}
	// Google refuses an increase without a contact e-mail ("Contact email
	// must be set in order to increase quota value", measured 2026-11-21).
	// A validateOnly request does not check this.
	if email == "" && !q.dryRun {
		fmt.Fprintln(out, "Google requires a contact e-mail for a quota increase. Give --email.")
		return 2, fmt.Errorf("quota request: no contact e-mail")
	}
	if q.dryRun {
		fmt.Fprintf(out, "Dry run: Google validates %d request(s) and changes nothing.\n", len(reqs))
	} else if !q.yes {
		fmt.Fprintf(out, "Send %d quota request(s) to Google for project %s with your credentials? Type yes to send: ", len(reqs), q.project)
		line, _ := in.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "yes" && a != "y" {
			fmt.Fprintln(out, "Nothing sent.")
			return 1, nil
		}
	}
	failed := 0
	for _, r := range reqs {
		err := gcpdoctor.SendQuotaRequest(ctx, api, q.project, r, email, q.dryRun)
		switch {
		case err != nil:
			failed++
			fmt.Fprintf(out, "FAIL %s = %s: %v\n", r.Key.Plain(), fmtNum(r.Value), err)
		case q.dryRun:
			fmt.Fprintf(out, "VALID %s = %s (preference %s; nothing sent)\n", r.Key.Plain(), fmtNum(r.Value), r.PrefID)
			u, body := gcpdoctor.QuotaRequestCall(q.project, r, email, false)
			b, _ := json.Marshal(body)
			fmt.Fprintf(out, "  API: PATCH %s\n  body: %s\n", u, b)
		default:
			fmt.Fprintf(out, "SENT %s = %s (preference %s)\n", r.Key.Plain(), fmtNum(r.Value), r.PrefID)
		}
	}
	if failed > 0 {
		if !q.dryRun {
			fmt.Fprintln(out, "A request needs the permission cloudquotas.quotas.update (roles/cloudquotas.admin) on the project.")
		}
		return 1, nil
	}
	if !q.dryRun {
		fmt.Fprintln(out, q.cmd("next: jobvm quota status"))
	}
	return 0, nil
}

func quotaStatus(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("quota status", flag.ContinueOnError)
	var c common
	c.bindInstall(fs)
	if err := parseFlags(fs, args, out, quotaUsage); err != nil {
		return 2, err
	}
	if err := c.check(); err != nil {
		return 2, err
	}
	api, err := newQuotaAPI(ctx, c.project)
	if err != nil {
		return 2, err
	}
	prefs, err := gcpdoctor.ListQuotaPrefs(ctx, api, c.project)
	if err != nil {
		return 1, fmt.Errorf("list quota preferences: %w", err)
	}
	fmt.Fprintf(out, "jobvm quota status: %s, %d Compute Engine quota request(s)\n", c.project, len(prefs))
	if len(prefs) == 0 {
		return 0, nil
	}
	sort.SliceStable(prefs, func(i, j int) bool { return prefs[i].UpdateTime.After(prefs[j].UpdateTime) })
	tw := texttable.New(out, 0)
	tw.NoJSON = true
	fmt.Fprintln(tw, "STATE\tQUOTA\tASKED\tGRANTED\tUPDATED\tID\tDETAIL")
	pending := 0
	for _, p := range prefs {
		g := "-"
		if p.HasGranted {
			g = fmtNum(p.Granted)
		}
		if p.State() == "pending" {
			pending++
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s ago\t%s\t%s\n", p.State(), p.Key().Plain(), fmtNum(p.Preferred), g,
			core.Short(quotaNow().Sub(p.UpdateTime)), p.ID, core.Trunc(p.StateDetail, 50))
	}
	tw.Flush()
	if pending > 0 {
		fmt.Fprintf(out, "%d request(s) pending. Google states no fixed review time. Google sends an e-mail when it decides.\n", pending)
	}
	return 0, nil
}

// quotaJSON is the JSON form of "jobvm quota plan --json".
type quotaJSON struct {
	Project  string             `json:"project"`
	PeakJobs int                `json:"peak_jobs"`
	Status   provider.Status    `json:"status"`
	Quotas   []quotaJSONLine    `json:"quotas"`
	Requests []quotaJSONRequest `json:"requests"`
	Events   []string           `json:"events,omitempty"`
	// Overflow has one entry for each overflow region (docs/multi-region.md).
	Overflow []quotaJSONRegion `json:"overflow,omitempty"`
}

type quotaJSONRegion struct {
	Region string          `json:"region"`
	Status provider.Status `json:"status"`
	Quotas []quotaJSONLine `json:"quotas"`
}

type quotaJSONLine struct {
	QuotaID    string            `json:"quota_id"`
	Name       string            `json:"name"` // the readable name
	Dimensions map[string]string `json:"dimensions,omitempty"`
	Unit       string            `json:"unit"`
	Need       float64           `json:"need"`
	PerJob     float64           `json:"per_job,omitempty"`
	Limit      *float64          `json:"limit,omitempty"`
	Usage      *float64          `json:"usage,omitempty"`
	Status     provider.Status   `json:"status"`
	Note       string            `json:"note,omitempty"`
}

type quotaJSONRequest struct {
	QuotaID      string            `json:"quota_id"`
	Name         string            `json:"name"`
	Dimensions   map[string]string `json:"dimensions,omitempty"`
	Current      float64           `json:"current"`
	Value        float64           `json:"value"`
	PreferenceID string            `json:"preference_id"`
	Update       bool              `json:"update"`
	Command      string            `json:"command"`
}

func jsonLines(lines []gcpdoctor.QuotaLine) []quotaJSONLine {
	out := []quotaJSONLine{}
	for _, l := range lines {
		j := quotaJSONLine{QuotaID: l.Key.ID, Name: l.Key.Plain(), Dimensions: l.Key.Dims(), Unit: l.Unit, Need: l.Peak, PerJob: l.PerJob, Status: l.Status, Note: l.Note}
		if l.HasLimit {
			v := l.Limit
			j.Limit = &v
		}
		if l.HasUsage {
			v := l.Usage
			j.Usage = &v
		}
		out = append(out, j)
	}
	return out
}

func writeQuotaJSON(out io.Writer, rep *gcpdoctor.QuotaReport, over []regionReport, reqs []gcpdoctor.QuotaRequest, project string) error {
	doc := quotaJSON{Project: project, PeakJobs: rep.Need.Config.PeakJobs, Status: rep.Status,
		Quotas: jsonLines(rep.Lines), Requests: []quotaJSONRequest{}}
	for _, o := range over {
		doc.Overflow = append(doc.Overflow, quotaJSONRegion{Region: o.Region, Status: o.Rep.Status, Quotas: jsonLines(o.Rep.Lines)})
	}
	for _, r := range reqs {
		doc.Requests = append(doc.Requests, quotaJSONRequest{QuotaID: r.Key.ID, Name: r.Key.Plain(), Dimensions: r.Key.Dims(), Current: r.Current,
			Value: r.Value, PreferenceID: r.PrefID, Update: r.Existing, Command: r.Command(project, "")})
	}
	for _, e := range rep.Events {
		doc.Events = append(doc.Events, e.Text(quotaNow()))
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

func fmtNum(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
