// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/events"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// timedLogs is Cloud Logging with the time limits of the filter.
type timedLogs struct {
	*fakeAPI
	now  time.Time
	ctl  []map[string]any            // the controller lines, newest first
	vm   map[string][]map[string]any // the log of each VM
	hook func(ctx context.Context, kind string) error
	mu   sync.Mutex
	read []string // the kinds of the reads
}

var (
	reFrom = regexp.MustCompile(`timestamp>="([^"]+)"`)
	reTo   = regexp.MustCompile(`timestamp<"([^"]+)"`)
	reVM   = regexp.MustCompile(`labels.instance_name="([^"]+)"`)
)

func (f *timedLogs) Post(ctx context.Context, _ string, in, out any) error {
	filter := in.(map[string]any)["filter"].(string)
	at := func(re *regexp.Regexp) time.Time {
		var t time.Time
		if m := re.FindStringSubmatch(filter); m != nil {
			t, _ = time.Parse(time.RFC3339, m[1])
		}
		return t
	}
	from, to := at(reFrom), at(reTo)
	kind, lines := "", []map[string]any(nil)
	switch m := reVM.FindStringSubmatch(filter); {
	case m != nil:
		kind, lines = "vm ", f.vm[m[1]]
	case strings.Contains(filter, "jsonPayload.runner="):
		kind = "started "
	case strings.Contains(filter, "AND NOT resource.labels.service_name"):
		kind = "other "
	default:
		lines = f.ctl
	}
	switch age := f.now.Sub(from); {
	case age > 6*24*time.Hour:
		kind += "full"
	case !to.IsZero():
		kind += "console"
	default:
		kind += "recent"
	}
	f.mu.Lock()
	f.read = append(f.read, kind)
	f.mu.Unlock()
	if f.hook != nil {
		if err := f.hook(ctx, kind); err != nil {
			return err
		}
	}
	var es []map[string]any
	for _, l := range lines {
		t, _ := time.Parse(time.RFC3339, l["timestamp"].(string))
		if !t.Before(from) && (to.IsZero() || t.Before(to)) {
			es = append(es, l)
		}
	}
	return decodeInto(map[string]any{"entries": es}, out)
}

// searchCase is a job that was queued ago before now and ran 2 minutes on
// the VM of another job.
func searchCase(name string, ago time.Duration, proved bool) *timedLogs {
	const origin = "value-of-the-test"
	f := &timedLogs{fakeAPI: newFakeAPI(), now: time.Now()}
	f.get[computeAPI+"projects/test-proj/aggregated/instances"] = map[string]any{"items": map[string]any{}}
	f.get["https://run.googleapis.com/v2/projects/test-proj/locations/us-central1/services/"+name+"-controller"] = map[string]any{
		"name": name + "-controller", "template": map[string]any{"containers": []any{map[string]any{"env": []any{
			map[string]any{"name": gcpdoctor.OriginEnv, "value": origin}, map[string]any{"name": gcpdoctor.OriginSinceEnv, "value": "2026-01-01T00:00:00Z"}}}}}}
	queued := f.now.Add(-ago)
	line := func(after time.Duration, event, reason, runner string) {
		at := queued.Add(after).UTC().Format(time.RFC3339)
		l := jobEvent(event, reason, "99", runner, map[string]any{"conclusion": "success"})
		l["timestamp"], l["receiveTimestamp"] = at, at
		if proved {
			l["jsonPayload"].(map[string]any)[events.OriginField] = origin
		}
		f.ctl = slices.Insert(f.ctl, 0, l)
	}
	line(0, "webhook.received", "queued", "")
	f.ctl[0]["jsonPayload"].(map[string]any)["details"] = map[string]any{"since_queued_ms": 900}
	line(time.Minute, "runner.started", "vm", name+"-55")
	line(3*time.Minute, "job.timeline", "complete", name+"-55")
	line(50*time.Minute, "job.project_records", "ok", "")
	f.vm = map[string][]map[string]any{name + "-55": {
		{"timestamp": queued.Add(time.Minute).UTC().Format(time.RFC3339), "textPayload": "jobvm-agent: runs the job 99"},
		{"timestamp": queued.Add(-time.Hour).UTC().Format(time.RFC3339), "textPayload": "jobvm-agent: starts before the job 99"}}}
	return f
}

// consoleSays serves the job of the console: it ended at end on the VM vm.
func consoleSays(t *testing.T, code int, end time.Time, vm string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" || r.URL.Query().Get("id") != "99" {
			t.Errorf("request %s", r.URL)
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": consoleapi.Job{JobID: "99", RunMS: 120_000, Ended: end.UTC().Format("2006-01-02 15:04:05") + " UTC",
			Phases: []consoleapi.Phase{{Phase: "queue_task", MS: 60_000}, {Phase: "job", MS: 120_000}}, Machine: []consoleapi.Fact{{Name: "VM", Value: vm}}}})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("JOBVM_CONSOLE_URL", srv.URL)
	t.Setenv("JOBVM_CONSOLE_TOKEN", "test-token")
}

// The short searches give the same output as the full search, and an answer
// with no proof does not count.
func TestLogSearch(t *testing.T) {
	const day = 24 * time.Hour
	blocked := func(ctx context.Context, kind string) error { // a full search with no end
		if strings.HasSuffix(kind, "full") {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	fails := func(kinds ...string) func(context.Context, string) error {
		return func(_ context.Context, kind string) error {
			if slices.Contains(kinds, kind) {
				return errors.New("HTTP 429: " + kind)
			}
			return nil
		}
	}
	for i, c := range []struct {
		name     string
		ago      time.Duration
		console  int // the HTTP status; 0: the console is off
		off      time.Duration
		unproved bool
		cut      bool // the job has no end record
		hook     func(context.Context, string) error
		err      string
	}{
		{name: "a new job needs no console and no full search", ago: 2 * time.Hour, hook: blocked},
		{name: "the console knows an old job", ago: 3 * day, console: 200, hook: blocked},
		{name: "the console is off", ago: 3 * day},
		{name: "the console has an error", ago: 3 * day, console: 500},
		{name: "the console names a wrong time", ago: 3 * day, console: 200, off: -10 * time.Hour},
		{name: "the logs do not have the end", ago: 3 * day, console: 200, cut: true},
		{name: "no proof of the start", ago: 2 * time.Hour, unproved: true},
		{name: "an error of the first search", ago: 2 * time.Hour, hook: fails("recent")},
		{name: "an error of the search with the console", ago: 3 * day, console: 200, hook: fails("console")},
		{name: "an error of the full search does not matter", ago: 3 * day, console: 200, hook: fails("full")},
		{name: "an error of the full search is not no logs", ago: 3 * day, hook: fails("full"), err: "HTTP 429: full"},
		{name: "an error of all searches", ago: 3 * day, console: 500, hook: fails("recent", "console", "full"), err: "HTTP 429"},
	} {
		t.Run(c.name, func(t *testing.T) {
			install := "search-" + string(rune('a'+i))
			f := searchCase(install, c.ago, !c.unproved)
			if c.cut {
				f.ctl = slices.DeleteFunc(f.ctl, func(l map[string]any) bool { return l["jsonPayload"].(map[string]any)["event"] == "job.timeline" })
			}
			if c.console != 0 {
				consoleSays(t, c.console, f.now.Add(-c.ago+3*time.Minute+c.off), install+"-55")
			}
			logs := func() (string, error) {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				var out bytes.Buffer
				_, err := jobLogs(ctx, f, common{provider: "gcp", project: "test-proj", region: "us-central1", name: install}, "99", false, 7*day, &out, f.now, nil)
				return out.String(), err
			}
			f.hook = c.hook
			got, err := logs()
			reads := slices.Clone(f.read)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Errorf("error %v, output:\n%s", err, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// The same search with the short searches broken.
			t.Setenv("JOBVM_CONSOLE_URL", "")
			f.hook = fails("recent", "console")
			f.read = nil
			want, err := logs()
			if err != nil {
				t.Fatal(err)
			}
			if vm := strings.Contains(got, "runs the job 99") && strings.Contains(got, "starts before the job 99"); got != want || vm == c.unproved || !strings.Contains(got, "job.project_records") {
				t.Errorf("reads %v\ngot:\n%s\nwant:\n%s", reads, got, want)
			}
			if c.ago < jobRecent && !c.unproved && c.hook != nil && slices.Contains(reads, "started full") {
				t.Errorf("slow reads for a new job: %v", reads)
			}
		})
	}
}

// A job of 3 days ago whose old webhook GitHub sent again 1 hour ago: the output has
// the older run too. A job that runs, with its age, needs no full search.
func TestLogSearchQueuedAgain(t *testing.T) {
	const day = 24 * time.Hour
	for _, c := range []struct {
		name    string
		age     time.Duration // of the job at the new line; 0: not in the line
		running bool
		second  bool // the old webhook made a second VM, which started
	}{{"search-again", 0, false, false}, {"search-age", 3 * day, false, false}, {"search-second", 0, false, true}, {"search-runs", time.Second, true, false}} {
		f := searchCase(c.name, 3*day, true)
		l := searchCase(c.name, time.Hour, true).ctl[3] // the line "queued"
		l["jsonPayload"].(map[string]any)["details"] = nil
		if c.age > 0 {
			l["jsonPayload"].(map[string]any)["details"] = map[string]any{"since_queued_ms": c.age.Milliseconds()}
		}
		if c.second {
			for _, n := range []string{"launch.done", "runner.started"} {
				x := searchCase(c.name, 50*time.Minute, true).ctl[2]
				p := x["jsonPayload"].(map[string]any)
				p["event"], p["message"], p["runner"] = n, "event "+n, c.name+"-99"
				if n == "launch.done" {
					p["details"] = map[string]any{"since_queued_ms": (3 * day).Milliseconds()}
				}
				f.ctl = slices.Insert(f.ctl, 0, x)
			}
			f.ctl = slices.Insert(f.ctl, 2, l)
			f.vm[c.name+"-99"] = []map[string]any{{"timestamp": f.now.Add(-40 * time.Minute).UTC().Format(time.RFC3339), "textPayload": "jobvm-agent: the second VM"}}
		} else {
			f.ctl = slices.Insert(f.ctl, 0, l)
		}
		if c.running {
			f.ctl = f.ctl[:1]
			f.hook = func(ctx context.Context, kind string) error {
				if kind == "full" {
					<-ctx.Done()
				}
				return ctx.Err()
			}
		}
		var out bytes.Buffer
		if _, err := jobLogs(t.Context(), f, common{provider: "gcp", project: "test-proj", region: "us-central1", name: c.name}, "99", false, 7*day, &out, f.now, nil); err != nil {
			t.Fatal(err)
		}
		if c.second && !strings.Contains(out.String(), "the second VM") {
			t.Errorf("no log of the second VM:\n%s", out.String())
		}
		want := "controller lines: 5"
		if c.running {
			want = "controller lines: 1"
		} else if c.second {
			want = "controller lines: 7"
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("%s: no %q in:\n%s", c.name, want, out.String())
		}
	}
}

// A job that waits for 1 hour has no VM and no start. After its lines, the other
// reads run at the same time, and with the proof of its age none is slow. The VM
// with its name can run another job at a later time.
func TestLogSearchWaiting(t *testing.T) {
	for _, proved := range []bool{true, false} {
		install := map[bool]string{true: "search-wait", false: "search-waitold"}[proved]
		f := searchCase(install, time.Hour, true)
		f.ctl = f.ctl[3:]
		if !proved { // an older controller
			f.ctl[0]["jsonPayload"].(map[string]any)["details"] = nil
		}
		f.vm = map[string][]map[string]any{install + "-99": {{"timestamp": f.now.Add(-time.Minute).UTC().Format(time.RFC3339), "textPayload": "jobvm-agent: a new VM"}}}
		var mu sync.Mutex
		runs, together := map[string]bool{}, false
		f.hook = func(ctx context.Context, kind string) error {
			mu.Lock()
			runs[kind] = true
			together = together || runs["started full"] && runs["vm full"]
			mu.Unlock()
			d := 100 * time.Millisecond
			if strings.HasSuffix(kind, "full") {
				d = 700 * time.Millisecond
			}
			select {
			case <-ctx.Done():
			case <-time.After(d):
			}
			mu.Lock()
			delete(runs, kind)
			mu.Unlock()
			return ctx.Err()
		}
		at := time.Now()
		var out bytes.Buffer
		if _, err := jobLogs(t.Context(), f, common{provider: "gcp", project: "test-proj", region: "us-central1", name: install}, "99", false, 7*24*time.Hour, &out, f.now, nil); err != nil {
			t.Fatal(err)
		}
		took := time.Since(at)
		if !strings.Contains(out.String(), "a new VM") || !strings.Contains(out.String(), "controller lines: 1") {
			t.Errorf("proved %v:\n%s", proved, out.String())
		}
		if proved && (took > 600*time.Millisecond || slices.Contains(f.read, "started full") || slices.Contains(f.read, "vm full")) || !proved && !together {
			t.Errorf("proved %v: %s, reads %v", proved, took, f.read)
		}
	}
}

// The VM with the name of the old job ran another job for 10 hours. A VM name gets
// the log of the whole life of the VM, also when the console knows the job.
func TestLogSearchVMName(t *testing.T) {
	const ago = 72 * time.Hour
	for _, console := range []bool{false, true} {
		install := map[bool]string{false: "search-vm", true: "search-vmc"}[console]
		f := searchCase(install, ago, true)
		ts := func(d time.Duration) string { return f.now.Add(d - ago).UTC().Format(time.RFC3339) }
		f.vm[install+"-99"] = []map[string]any{{"timestamp": ts(10 * time.Hour), "textPayload": "jobvm-agent: the end of the job 77"}, {"timestamp": ts(time.Minute), "textPayload": "jobvm-agent: the boot"}}
		l := jobEvent("vm.deleted", "job_done", "77", install+"-99", nil)
		l["timestamp"], l["receiveTimestamp"] = ts(10*time.Hour), ts(10*time.Hour)
		f.ctl = slices.Insert(f.ctl, 0, l)
		if console {
			consoleSays(t, 200, f.now.Add(3*time.Minute-ago), install+"-55")
			f.hook = func(ctx context.Context, kind string) error { // a slow full search
				if kind == "full" {
					select {
					case <-ctx.Done():
					case <-time.After(time.Second):
					}
				}
				return ctx.Err()
			}
		}
		var out bytes.Buffer
		if _, err := jobLogs(t.Context(), f, common{provider: "gcp", project: "test-proj", region: "us-central1", name: install}, install+"-99", false, 7*24*time.Hour, &out, f.now, nil); err != nil {
			t.Fatal(err)
		}
		for _, w := range []string{"the end of the job 77", "the boot", "vm.deleted", "(last 7d)"} {
			if !strings.Contains(out.String(), w) {
				t.Errorf("console %v: no %q in:\n%s", console, w, out.String())
			}
		}
	}
}

// The token of an install from Secret Manager never goes to an address of the
// environment that is not of the same install.
func TestConsoleTokenOneSource(t *testing.T) {
	got := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { got++ }))
	defer srv.Close()
	f := searchCase("search-token", 3*24*time.Hour, true)
	svc := "https://run.googleapis.com/v2/projects/test-proj/locations/us-central1/services/search-token-controller"
	m := f.get[svc].(map[string]any)
	m["uri"] = "https://ctl.example.run.app"
	c0 := m["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	c0["env"] = append(c0["env"].([]any), map[string]any{"name": "JOBVM_CONSOLE_TOKEN", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "search-token-console-token", "version": "latest"}}})
	f.get["https://secretmanager.googleapis.com/v1/projects/test-proj/secrets/search-token-console-token/versions/latest:access"] = map[string]any{"payload": map[string]any{"data": "c2VjcmV0LXZhbHVl"}}
	c := common{provider: "gcp", project: "test-proj", region: "us-central1", name: "search-token"}
	cloud := func() (gcpdoctor.API, error) { return f, nil }
	t.Setenv("JOBVM_CONSOLE_TOKEN", "")
	t.Setenv("JOBVM_CONSOLE_URL", srv.URL)
	for _, flag := range []string{"", srv.URL} {
		a, err := consoleTarget(t.Context(), c, flag, cloud)
		if a != nil || err == nil || targetCode(err) != 2 || !strings.Contains(err.Error(), "JOBVM_CONSOLE_TOKEN") || strings.Contains(err.Error(), "secret-value") {
			t.Errorf("flag %q: %v, code %d", flag, err, targetCode(err))
		}
	}
	var out bytes.Buffer
	if found, err := jobLogs(t.Context(), f, c, "99", false, 7*24*time.Hour, &out, f.now, nil); err != nil || !found || !strings.Contains(out.String(), "controller lines: 4") {
		t.Errorf("logs: %v %v\n%s", found, err, out.String())
	}
	if got != 0 {
		t.Errorf("the other server got %d requests", got)
	}
	// The address of the install itself works, and a token of the user goes to the
	// address of the user.
	t.Setenv("JOBVM_CONSOLE_URL", "https://ctl.example.run.app/console")
	if a, err := consoleTarget(t.Context(), c, "", cloud); err != nil || a.Base != "https://ctl.example.run.app" || a.Token != "secret-value" {
		t.Errorf("the own address: %v", err)
	}
	t.Setenv("JOBVM_CONSOLE_URL", srv.URL)
	t.Setenv("JOBVM_CONSOLE_TOKEN", "mine")
	if a, err := consoleTarget(t.Context(), c, "", cloud); err != nil || a.Base != srv.URL || a.Token != "mine" {
		t.Errorf("both of the user: %v", err)
	}
	// A token alone can be of another install: no command sends it, or reads the
	// cloud.
	t.Setenv("JOBVM_CONSOLE_URL", "")
	reads := 0
	a, err := consoleTarget(t.Context(), c, "", func() (gcpdoctor.API, error) { reads++; return f, nil })
	if a != nil || err == nil || targetCode(err) != 2 || !strings.Contains(err.Error(), "JOBVM_CONSOLE_URL") || strings.Contains(err.Error(), "mine") || reads != 0 {
		t.Errorf("a token with no address: %v, %d reads", err, reads)
	}
	if _, _, ok := consoleJobTimes(t.Context(), f, c, "99"); ok {
		t.Error("logs used a token with no address")
	}
}

// Each command that asks the console refuses a token with no address, also MCP.
func TestConsoleTokenAlone(t *testing.T) {
	t.Setenv("JOBVM_CONSOLE_TOKEN", "secret-value")
	t.Setenv("JOBVM_CONSOLE_URL", "")
	for _, cmd := range [][]string{{"overview"}, {"jobs"}, {"optimize"}, {"mcp"}, {"insights", "--source", "findings"}, {"cache", "report", "--console"}, {"rightsize", "--console"}} {
		var out bytes.Buffer
		code, err := run(t.Context(), append(cmd, "--project", "test-proj"), &out)
		if code != 2 || !errors.As(err, new(errTokenAlone)) || strings.Contains(out.String()+err.Error(), "secret-value") {
			t.Errorf("%v: code %d, %v", cmd, code, err)
		}
	}
}

// A search of a short period has no short search.
func TestLogSearchShortPeriod(t *testing.T) {
	f := searchCase("search-short", time.Hour, true)
	var out bytes.Buffer
	if _, err := jobLogs(t.Context(), f, common{provider: "gcp", project: "test-proj", region: "us-central1", name: "search-short"}, "99", false, 5*time.Hour, &out, f.now, nil); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range f.read {
		if r == "recent" {
			n++
		}
	}
	if n != 1 || !strings.Contains(out.String(), "controller lines: 4") {
		t.Errorf("reads %v\n%s", f.read, out.String())
	}
}
