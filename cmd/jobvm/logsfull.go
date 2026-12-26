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
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	scrubpkg "github.com/jobvm/cli/internal/scrub"
	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/internal/vmnames"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// jobvm logs --full: one diagnostic archive (tar.gz) for one job. All
// calls are read-only. scrub.go keeps secrets out of the archive.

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

// repoRE matches OWNER/NAME of a GitHub repository.
var repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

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
	name    string
	data    []byte
	checked bool // removeLeaks read the file
}

func (a *archive) add(name string, data []byte) {
	a.put(name, []byte(scrub(string(data))))
}

// put adds a file that is already scrubbed. A name can come from a log.
func (a *archive) put(name string, data []byte) {
	a.files = append(a.files, archiveFile{name: scrub(name), data: data})
}

// addJSON scrubs each string of v before the encoding: in the encoded text
// a rule does not see all, and it can break the JSON.
func (a *archive) addJSON(name string, v any) {
	raw, err := json.Marshal(v)
	if err == nil {
		raw, err = scrubpkg.JSON(raw)
	}
	var b bytes.Buffer
	if err == nil {
		err = json.Indent(&b, raw, "", "  ")
	}
	if err != nil {
		a.note("%s: %v", name, err)
		return
	}
	b.WriteByte('\n')
	a.put(name, b.Bytes())
}

func (a *archive) note(format string, args ...any) {
	a.notes = append(a.notes, fmt.Sprintf(format, args...))
}

// removeLeaks runs the last check on each file. It replaces each line, or
// each string of a JSON line, in which the check still finds a secret. So
// the archive never has text that the check does not accept, and a wrong
// hit costs one line, not the archive. The notes name the place and the
// form, never the value.
func (a *archive) removeLeaks() {
	for i := range a.files {
		f := &a.files[i]
		if l := leak(f.name); l != "" {
			f.name = fmt.Sprintf("file-%d%s", i+1, filepath.Ext(f.name))
			if leak(f.name) != "" {
				f.name = fmt.Sprintf("file-%d", i+1)
			}
			a.note("%s: "+lastCheck+"found a %s in the name of the file and removed the name", f.name, l)
		}
		l := leak(string(f.data))
		if l != "" {
			f.removeLeaks(a, l)
		}
		f.checked = true
	}
}

func leakMark(l string) string { return redacted + " (the last check found a " + l + ")" }

func (f *archiveFile) removeLeaks(a *archive, l string) {
	switch filepath.Ext(f.name) {
	case ".json":
		f.data = cleanJSON(f.data, l, "  ")
		a.note("%s: "+lastCheck+"found a %s after the scrub and removed the text", f.name, l)
	default:
		lines := strings.Split(string(f.data), "\n")
		rows := strings.HasSuffix(f.name, ".jsonl")
		first, n := 0, 0
		for i, line := range lines {
			hit := leak(line)
			// A value can be on the line after its key.
			if hit == "" && i > 0 && !rows {
				hit = leak(lines[i-1] + "\n" + line)
			}
			if hit == "" {
				continue
			}
			if n++; n == 1 {
				first, l = i+1, hit
			}
			if rows {
				lines[i] = string(cleanJSON([]byte(line), hit, ""))
			} else {
				lines[i] = leakMark(hit)
			}
		}
		f.data = []byte(strings.Join(lines, "\n"))
		a.note("%s: "+lastCheck+"found a %s after the scrub in line %d (%d lines in all) and removed the text", f.name, l, first, n)
	}
	if hit := leak(string(f.data)); hit != "" {
		b, _ := json.Marshal(map[string]string{"text": leakMark(hit)})
		f.data = append(b, '\n')
		a.note("%s: "+lastCheck+"still found a %s and removed the file", f.name, hit)
	}
}

// cleanJSON replaces each string of a JSON document in which the check
// finds a secret. When that is not enough, it replaces the document.
func cleanJSON(raw []byte, l, indent string) []byte {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	err := dec.Decode(&v)
	v = cleanValue(v)
	b := encodeJSON(v, indent)
	if err != nil || leak(string(b)) != "" {
		b = encodeJSON(map[string]string{"text": leakMark(l)}, indent)
	}
	if indent == "" {
		return bytes.TrimRight(b, "\n") // the caller joins the lines
	}
	return b
}

func encodeJSON(v any, indent string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	_ = enc.Encode(v)
	return b.Bytes()
}

func cleanValue(v any) any {
	switch x := v.(type) {
	case string:
		if l := leak(x); l != "" {
			return leakMark(l)
		}
	case []any:
		for i := range x {
			x[i] = cleanValue(x[i])
		}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if l := leak(k); l != "" {
				k = leakMark(l)
			}
			out[k] = cleanValue(e)
		}
		return out
	}
	return v
}

// check returns an error when a file still has a form of a secret after the
// scrub. It names the form and the line, and never the value.
func (f archiveFile) check() error {
	l := leak(string(f.data))
	if l == "" {
		if l = leak(f.name); l == "" {
			return nil
		}
		return fmt.Errorf("the name of a file has a %s after the scrub; no archive written", l)
	}
	where := f.name
	for i, line := range strings.Split(string(f.data), "\n") {
		if leak(line) != "" {
			where = fmt.Sprintf("%s, line %d", f.name, i+1)
			break
		}
	}
	return fmt.Errorf("%s: a %s is still there after the scrub; no archive written", where, l)
}

// write writes the tar.gz. It refuses a file with a secret (check): this
// is a fault of JobVM, because removeLeaks ran before.
func (a *archive) write(w io.Writer, now time.Time) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, f := range a.files {
		if !f.checked {
			if err := f.check(); err != nil {
				return err
			}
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

// scrubRows returns the rows with each string scrubbed. The guest agent
// writes one entry for each line. So a private key can be in many entries:
// all entries from its first line to its last line lose their text.
func scrubRows(rows []logRow) []logRow {
	out := make([]logRow, len(rows))
	open, first := false, 0 // first is the row before the key
	for i, r := range rows {
		raw, err := json.Marshal(r)
		was := open
		if open = scrubpkg.OpenKey(string(raw), open); !open {
			first = i
		} else if i-first > scrubpkg.MaxKeyLines {
			open = false // only the text of a begin line: a key is shorter
		}
		out[i] = logRow{Time: r.Time, Severity: r.Severity, Log: scrub(r.Log), Text: redacted}
		if was || err != nil {
			continue
		}
		clean, err := scrubpkg.JSON(raw)
		if err != nil {
			continue
		}
		var c logRow
		dec := json.NewDecoder(bytes.NewReader(clean))
		dec.UseNumber()
		if dec.Decode(&c) == nil {
			out[i] = c
		}
	}
	return out
}

// logJSONLines encodes rows that scrubRows returned.
func logJSONLines(rows []logRow) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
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

// controllerFilter selects the entries of the job from the services of one
// install: another install in the project can have entries of the same job.
func controllerFilter(install string, t fullTarget, since string) string {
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
	return fmt.Sprintf(`resource.type="cloud_run_revision" AND %s AND timestamp>=%q AND (%s)`,
		gcpdoctor.ServiceClause(install), since, strings.Join(or, " OR "))
}

// writeFullLogs builds the archive and writes it to path. It returns the
// summary lines.
func writeFullLogs(ctx context.Context, d fullDeps, c common, t fullTarget, since time.Duration, path string) ([]string, error) {
	a := &archive{}
	ts := d.Now.Add(-since).UTC().Format(time.RFC3339)

	// 1. The controller entries of the job.
	ces, err := gcpdoctor.ReadLogs(ctx, d.API, c.project, controllerFilter(c.name, t, ts), 2000)
	var ctl []logRow
	if err != nil {
		a.note("controller log: %v", err)
	}
	for i := len(ces) - 1; i >= 0; i-- {
		ctl = append(ctl, rowOf(ces[i]))
	}
	clean := scrubRows(ctl)
	a.put("controller.jsonl", logJSONLines(clean))
	var launch []logRow
	vms := map[string]bool{t.VM: true}
	jobURL := ""
	for i, r := range ctl {
		if launchMessage(r) {
			launch = append(launch, clean[i])
		}
		for _, k := range []string{"vm", "name"} {
			if v := str(r.Fields[k]); strings.HasPrefix(v, t.VM) && runnerRE.MatchString(v) {
				vms[v] = true
			}
		}
		// The VM that ran the job: the runner of the in_progress webhook.
		// It can be the VM of another job (docs/architecture.md, swap).
		// The name is a folder in the archive, and a job can write a false
		// line: only a name that can be a VM name counts.
		if act := str(r.Fields["action"]); (act == "in_progress" || act == "completed") && runnerRE.MatchString(str(r.Fields["runner"])) {
			vms[str(r.Fields["runner"])] = true
		}
		if t.Repo == "" {
			if v := str(r.Fields["repo"]); repoRE.MatchString(v) {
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
		silent := provider.SilentZones(err)
		if len(silent) > 0 {
			silent = gcpdoctor.Discover(ctx, d.API, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region}).OwnZones(silent)
		} else if err != nil {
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
				text = scrub(text)
				a.put(dir+"serial.log", []byte(text))
				vmLines = append(vmLines, strings.Split(text, "\n")...)
			}
		} else if len(silent) > 0 {
			a.note("%s: no answer from %s, so the VM can still be there; no instance description, metadata or serial console. Run the command again later", name, strings.Join(silent, ", "))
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
			rows = append(rows, rowOf(es[i]))
		}
		rows = scrubRows(rows)
		for _, r := range rows {
			vmLines = append(vmLines, r.Text)
		}
		if len(rows) > 0 {
			a.put(dir+"cloud-logging.jsonl", logJSONLines(rows))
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
			a.addJSON("doctor.json", json.RawMessage(b))
		}
	} else {
		a.note("doctor: skipped (--no-doctor)")
	}

	// 5. The last check and the summary.
	a.removeLeaks()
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
	sum = append(sum, "", "Secrets: the VM metadata uses an allow list, and all text is scrubbed (tokens, keys, passwords, signed URLs).",
		"The scrub knows only common forms of secrets. Read the files before you send the archive.")
	// The caller prints the lines too. A value can have an escape sequence
	// or a line feed. The scrub is first: it needs the escape sequences.
	for i := range sum {
		sum[i] = textcut.Printable(scrub(sum[i]))
	}
	s := &archive{files: []archiveFile{{name: "summary.txt", data: []byte(scrub(strings.Join(sum, "\n")) + "\n")}}}
	s.removeLeaks()
	sum = strings.Split(strings.TrimSuffix(string(s.files[0].data), "\n"), "\n")
	a.files = append(s.files, a.files...)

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

// printSummary prints the head of the summary, and each note of the last
// check: the user must know that a text is not in the archive.
func printSummary(w io.Writer, sum []string) {
	head := true
	for _, l := range sum {
		head = head && !strings.HasPrefix(l, "files:")
		if head && l != "" || strings.Contains(l, ": "+lastCheck) {
			fmt.Fprintln(w, strings.TrimSpace(l))
		}
	}
}

// lastCheck is the start of each note of removeLeaks.
const lastCheck = "the last check "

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
	printSummary(w, sum)
	fmt.Fprintln(w, "archive:", out)
	fmt.Fprintln(w, "Read the archive before you send it: the scrub knows only common forms of secrets.")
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
