// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/vmnames"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// jobvm logs --full: one diagnostic archive (tar.gz) for one job. All
// calls are read-only. The archive never holds a secret (scrub.go).

const computeAPI = "https://compute.googleapis.com/compute/v1/"

// fullTarget is what the argument names.
type fullTarget struct {
	JobID string // "" for a VM without a job ID (a pool VM)
	RunID string
	Repo  string // owner/name, when known
	VM    string // the first VM name of the job
}

// reJobURL matches a job URL of github.com, a GHES host or a GHE.com
// subdomain (docs/ghes.md): https://HOST/OWNER/REPO/actions/runs/RUN/job/JOB.
var reJobURL = regexp.MustCompile(`^https://[^/]+/([^/]+/[^/]+)/actions/runs/(\d+)/jobs?/(\d+)`)

// parseTarget reads a job ID, a GitHub job URL or a VM name.
func parseTarget(install, arg string) (fullTarget, error) {
	n := vmnames.NamesFor(install)
	if m := reJobURL.FindStringSubmatch(arg); m != nil {
		id, _ := strconv.ParseInt(m[3], 10, 64)
		return fullTarget{JobID: m[3], RunID: m[2], Repo: m[1], VM: n.Job(id)}, nil
	}
	if strings.HasPrefix(arg, "http") {
		return fullTarget{}, fmt.Errorf("%q: want a job URL https://github.com/OWNER/REPO/actions/runs/RUN/job/JOB", arg)
	}
	if id, err := strconv.ParseInt(arg, 10, 64); err == nil && id > 0 {
		return fullTarget{JobID: arg, VM: n.Job(id)}, nil
	}
	if !regexp.MustCompile(`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`).MatchString(arg) {
		return fullTarget{}, fmt.Errorf("%q: want a job ID, a job URL or a VM name", arg)
	}
	t := fullTarget{VM: arg}
	if id, _, ok := n.ParseJob(arg); ok {
		t.JobID = strconv.FormatInt(id, 10)
	}
	return t, nil
}

// fullDeps are the outside calls. Tests replace them.
type fullDeps struct {
	API   gcpdoctor.API
	GH    *core.GH
	Token string // the operator's GitHub token; "" skips the GitHub part
	// Doctor returns the JSON of the deployed checks, or an error. Nil
	// skips the doctor part.
	Doctor func(ctx context.Context) ([]byte, error)
	Now    time.Time
}

// archive collects the files of the diagnostic archive.
type archive struct {
	files []archiveFile
	notes []string
}

type archiveFile struct {
	name string
	data []byte
}

func (a *archive) add(name string, data []byte) {
	a.files = append(a.files, archiveFile{name, []byte(scrub(string(data)))})
}

func (a *archive) addJSON(name string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		a.note("%s: %v", name, err)
		return
	}
	a.add(name, append(b, '\n'))
}

func (a *archive) note(format string, args ...any) {
	a.notes = append(a.notes, fmt.Sprintf(format, args...))
}

// write writes the tar.gz. It refuses a file that still has a strong
// secret shape after scrub.
func (a *archive) write(w io.Writer, now time.Time) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, f := range a.files {
		if l := leak(string(f.data)); l != "" {
			return fmt.Errorf("%s: a secret shape survived the scrub (%s); no archive written", f.name, l)
		}
		h := &tar.Header{Name: f.name, Mode: 0o600, Size: int64(len(f.data)), ModTime: now, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := tw.Write(f.data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// logRow is one log entry in the archive.
type logRow struct {
	Time     time.Time      `json:"time"`
	Severity string         `json:"severity,omitempty"`
	Log      string         `json:"log,omitempty"`
	Text     string         `json:"text,omitempty"`
	Fields   map[string]any `json:"fields,omitempty"`
}

func rowOf(e gcpdoctor.LogEntry) logRow {
	r := logRow{Time: e.Timestamp, Severity: e.Severity, Text: e.Text()}
	if i := strings.LastIndex(e.LogName, "/logs/"); i >= 0 {
		r.Log, _ = url.PathUnescape(e.LogName[i+6:])
	}
	if len(e.JSONPayload) > 0 {
		r.Fields = map[string]any{}
		for k, v := range e.JSONPayload {
			if k != "message" {
				r.Fields[k] = v
			}
		}
	}
	return r
}

func logJSONLines(rows []logRow) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, r := range rows {
		_ = enc.Encode(r)
	}
	return b.Bytes()
}

// launchMessage tells if a controller message is part of the launch
// decision: the options tried, the fallbacks and the errors.
func launchMessage(r logRow) bool {
	for _, p := range []string{"launch", "launcher:", "vm created", "quota exceeded", "no capacity", "overflow:",
		"spot flip", "sticky disk", "swap:", "pool:", "fail fast", "spend", "repository config", "relaunch"} {
		if strings.HasPrefix(r.Text, p) {
			return true
		}
	}
	return r.Severity == "WARNING" || r.Severity == "ERROR" || r.Severity == "CRITICAL"
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	}
	return ""
}

// controllerFilter selects the controller entries of the job.
func controllerFilter(t fullTarget, since string) string {
	var or []string
	if t.JobID != "" {
		or = append(or, "jsonPayload.job="+t.JobID, fmt.Sprintf("jsonPayload.job=%q", t.JobID))
		// The events have job_id. After a swap, a cache.op event of the
		// job names the VM of another job: only job_id finds it.
		if c := jobIDClause(t.JobID); c != "" {
			or = append(or, strings.TrimPrefix(c, " OR "))
		}
	}
	re := "^" + regexp.QuoteMeta(t.VM) + "(-[a-z0-9]+)*$"
	or = append(or, fmt.Sprintf("jsonPayload.vm=~%q", re), fmt.Sprintf("jsonPayload.name=~%q", re))
	return fmt.Sprintf(`resource.type="cloud_run_revision" AND timestamp>=%q AND (%s)`, since, strings.Join(or, " OR "))
}

// writeFullLogs builds the archive and writes it to path. It returns the
// summary lines.
func writeFullLogs(ctx context.Context, d fullDeps, c common, t fullTarget, since time.Duration, path string) ([]string, error) {
	a := &archive{}
	ts := d.Now.Add(-since).UTC().Format(time.RFC3339)

	// 1. The controller entries of the job.
	ces, err := gcpdoctor.ReadLogs(ctx, d.API, c.project, controllerFilter(t, ts), 2000)
	var ctl []logRow
	if err != nil {
		a.note("controller log: %v", err)
	}
	for i := len(ces) - 1; i >= 0; i-- {
		ctl = append(ctl, rowOf(ces[i]))
	}
	a.add("controller.jsonl", logJSONLines(ctl))
	var launch []logRow
	vms := map[string]bool{t.VM: true}
	jobURL := ""
	for _, r := range ctl {
		if launchMessage(r) {
			launch = append(launch, r)
		}
		for _, k := range []string{"vm", "name"} {
			if v := str(r.Fields[k]); strings.HasPrefix(v, t.VM) {
				vms[v] = true
			}
		}
		// The VM that ran the job: the runner of the in_progress webhook.
		// It can be the VM of another job (docs/architecture.md, swap).
		if act := str(r.Fields["action"]); (act == "in_progress" || act == "completed") && str(r.Fields["runner"]) != "" {
			vms[str(r.Fields["runner"])] = true
		}
		if t.Repo == "" {
			if v := str(r.Fields["repo"]); strings.Count(v, "/") == 1 {
				t.Repo = v
			}
		}
		if u := str(r.Fields["job_url"]); u != "" {
			jobURL = u
		}
	}
	a.addJSON("launch.json", map[string]any{
		"about":   "The controller entries of the launch decision: the options tried, fallbacks, errors and warnings.",
		"entries": launch,
	})

	// 2. Each VM: description, metadata, serial console, Cloud Logging.
	names := make([]string, 0, len(vms))
	for n := range vms {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > 6 {
		a.note("%d VM names; the archive has the first 6", len(names))
		names = names[:6]
	}
	var cacheLines, collectorLines []string
	for _, name := range names {
		zone, err := gcpdoctor.FindVM(ctx, d.API, c.project, "", name)
		if err != nil {
			a.note("%s: find VM: %v", name, err)
		}
		dir := "vm/" + name + "/"
		var vmLines []string
		if zone != "" {
			var inst map[string]any
			if err := d.API.Get(ctx, fmt.Sprintf("%sprojects/%s/zones/%s/instances/%s", computeAPI, c.project, zone, name), &inst); err != nil {
				a.note("%s: instance: %v", name, err)
			} else {
				md, dropped := sanitizeInstance(inst)
				a.addJSON(dir+"instance.json", inst)
				a.addJSON(dir+"metadata.json", md)
				if len(dropped) > 0 {
					a.note("%s: metadata keys not in the archive (not on the allow list): %s", name, strings.Join(dropped, ", "))
				}
			}
			text, err := gcpdoctor.SerialOutput(ctx, d.API, c.project, zone, name)
			if err != nil {
				a.note("%s: serial console: %v", name, err)
			} else {
				a.add(dir+"serial.log", []byte(text))
				vmLines = append(vmLines, strings.Split(text, "\n")...)
			}
		} else {
			a.note("%s: the VM is gone; no instance description, metadata or serial console", name)
		}
		filter := fmt.Sprintf(`resource.type="gce_instance" AND labels.instance_name=%q AND timestamp>=%q`, name, ts)
		es, err := gcpdoctor.ReadLogs(ctx, d.API, c.project, filter, 5000)
		if err != nil {
			a.note("%s: VM log: %v", name, err)
		}
		var rows []logRow
		for i := len(es) - 1; i >= 0; i-- {
			r := rowOf(es[i])
			rows = append(rows, r)
			vmLines = append(vmLines, r.Text)
		}
		if len(rows) > 0 {
			a.add(dir+"cloud-logging.jsonl", logJSONLines(rows))
		} else {
			a.note("%s: no VM entries in Cloud Logging since %s", name, ts)
		}
		for _, l := range vmLines {
			switch {
			case strings.Contains(l, "jobvm-cache") || strings.Contains(l, "jobvm-agent: cache") || strings.Contains(l, "build-caches:") || strings.Contains(l, "git-cache:"):
				cacheLines = append(cacheLines, name+" "+l)
			case strings.Contains(l, "otelcol") || strings.Contains(l, "jobvm-agent: otel"):
				collectorLines = append(collectorLines, name+" "+l)
			}
		}
	}
	if len(cacheLines) > 0 {
		a.add("cache.log", []byte(strings.Join(cacheLines, "\n")+"\n"))
	} else {
		a.note("cache.log: no cache server lines (cache off, or no VM logs)")
	}
	if len(collectorLines) > 0 {
		a.add("collector.log", []byte(strings.Join(collectorLines, "\n")+"\n"))
	} else {
		a.note("collector.log: no collector lines (vm_collector google, telemetry off, or no VM logs)")
	}

	// 3. The GitHub job, with the operator's credentials.
	switch {
	case t.JobID == "":
		a.note("github: no job ID")
	case t.Repo == "":
		a.note("github: the repository is unknown (give the job URL)")
	case d.Token == "":
		a.note("github: no GitHub token (GITHUB_TOKEN or gh auth token); skipped")
	default:
		var job map[string]any
		if _, err := d.GH.Get(ctx, d.Token, "/repos/"+t.Repo+"/actions/jobs/"+t.JobID, &job); err != nil {
			a.note("github: %v", err)
		} else {
			keep := map[string]any{}
			for _, k := range []string{"id", "run_id", "run_attempt", "html_url", "status", "conclusion", "created_at",
				"started_at", "completed_at", "name", "workflow_name", "head_branch", "head_sha", "labels",
				"runner_id", "runner_name", "runner_group_name", "steps"} {
				if v, ok := job[k]; ok {
					keep[k] = v
				}
			}
			a.addJSON("github-job.json", keep)
		}
	}

	// 4. The doctor result (deployed stage, no secret access).
	if d.Doctor != nil {
		if b, err := d.Doctor(ctx); err != nil {
			a.note("doctor: %v", err)
		} else {
			a.add("doctor.json", b)
		}
	} else {
		a.note("doctor: skipped (--no-doctor)")
	}

	// 5. The summary.
	sum := []string{
		"jobvm logs --full",
		"created: " + d.Now.UTC().Format(time.RFC3339),
		"cli: " + versionString(),
		fmt.Sprintf("install: %s, project %s, region %s", c.name, c.project, c.region),
		fmt.Sprintf("job: %s, run: %s, repo: %s, url: %s", or(t.JobID, "-"), or(t.RunID, "-"), or(t.Repo, "-"), or(jobURL, "-")),
		"VMs: " + strings.Join(names, ", "),
		fmt.Sprintf("controller entries: %d (launch decision: %d)", len(ctl), len(launch)),
		"search window: since " + ts,
		"",
		"files:",
	}
	for _, f := range a.files {
		sum = append(sum, fmt.Sprintf("  %s (%d bytes)", f.name, len(f.data)))
	}
	sum = append(sum, "", "notes:")
	for _, n := range a.notes {
		sum = append(sum, "  "+n)
	}
	sum = append(sum, "", "Secrets: the VM metadata uses an allow list, and all text is scrubbed (tokens, keys, passwords, signed URLs).")
	a.files = append([]archiveFile{{name: "summary.txt", data: []byte(scrub(strings.Join(sum, "\n") + "\n"))}}, a.files...)

	var buf bytes.Buffer
	if err := a.write(&buf, d.Now); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		return nil, err
	}
	return sum, nil
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// sanitizeInstance replaces the metadata of an instance description with
// the allowed keys. It returns the metadata document and the dropped key
// names.
func sanitizeInstance(inst map[string]any) (map[string]any, []string) {
	items := map[string]string{}
	if md, ok := inst["metadata"].(map[string]any); ok {
		if list, ok := md["items"].([]any); ok {
			for _, it := range list {
				m, _ := it.(map[string]any)
				k, _ := m["key"].(string)
				v, _ := m["value"].(string)
				if k != "" {
					items[k] = v
				}
			}
		}
	}
	kept, scripts, dropped := filterMetadata(items)
	doc := map[string]any{"values": kept, "scripts": scripts, "dropped_keys": dropped}
	inst["metadata"] = map[string]any{"note": "see metadata.json (allow list)"}
	return doc, dropped
}

// logsFull runs "jobvm logs --full".
func logsFull(ctx context.Context, c common, arg, out string, since time.Duration, noDoctor bool, w io.Writer) error {
	t, err := parseTarget(c.name, arg)
	if err != nil {
		return err
	}
	api, err := gcpAPI(ctx, c)
	if err != nil {
		return err
	}
	now := time.Now()
	if out == "" {
		id := t.JobID
		if id == "" {
			id = t.VM
		}
		out = fmt.Sprintf("jobvm-logs-%s-%s.tar.gz", id, now.UTC().Format("20060102T150405Z"))
	}
	h, err := cliHost("")
	if err != nil {
		return err
	}
	d := fullDeps{API: api, GH: cliGH(h), Token: githubToken(ctx, h), Now: now}
	if !noDoctor {
		d.Doctor = func(ctx context.Context) ([]byte, error) { return deployedDoctorJSON(ctx, c) }
	}
	sum, err := writeFullLogs(ctx, d, c, t, since, out)
	if err != nil {
		return err
	}
	for _, l := range sum {
		if strings.HasPrefix(l, "files:") {
			break
		}
		if l != "" {
			fmt.Fprintln(w, l)
		}
	}
	fmt.Fprintln(w, "archive:", out)
	return nil
}

// deployedDoctorJSON runs the deployed checks of the provider without the
// GitHub checks and without secret access.
func deployedDoctorJSON(ctx context.Context, c common) ([]byte, error) {
	doc, err := provider.NewDoctor(c.provider)
	if err != nil {
		return nil, err
	}
	inst, checks, err := doc.Discover(ctx, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region,
		Params: map[string]string{}})
	if err != nil {
		return nil, err
	}
	if inst == nil {
		return nil, errors.New("no install")
	}
	inst.GitHubCredential = nil
	stages := []core.Stage{core.Deployed}
	reports := core.Run(ctx, core.SelectStages(checks, stages), 8, 60*time.Second)
	var b bytes.Buffer
	if err := core.WriteDoc(&b, core.NewDoc(inst, stages, reports, "")); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
