// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// slowAPI answers each call after 1 s. It records the URLs of the calls
// and the most calls at the same time.
type slowAPI struct {
	gcpdoctor.API
	mu        sync.Mutex
	urls      []string
	now, most int
}

func (s *slowAPI) call(url string) func() {
	s.mu.Lock()
	s.urls = append(s.urls, url)
	s.now++
	s.most = max(s.most, s.now)
	s.mu.Unlock()
	time.Sleep(time.Second)
	return func() { s.mu.Lock(); s.now--; s.mu.Unlock() }
}

func (s *slowAPI) Get(ctx context.Context, url string, out any) error {
	defer s.call(url)()
	return s.API.Get(ctx, url, out)
}

func (s *slowAPI) Post(ctx context.Context, url string, in, out any) error {
	defer s.call(url)()
	return s.API.Post(ctx, url, in, out)
}

// slowGitHub answers each call after 1 s: one queued job in each
// repository, and HTTP 500 for acme/bad.
type slowGitHub struct{}

func (slowGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	time.Sleep(time.Second)
	code, v := 200, map[string]any{"workflow_runs": []any{map[string]any{"id": 1}}}
	switch {
	case strings.HasPrefix(r.URL.Path, "/repos/acme/bad/"):
		code, v = 500, map[string]any{"message": "boom"}
	case strings.HasSuffix(r.URL.Path, "/jobs"):
		v = map[string]any{"jobs": []any{map[string]any{"id": 11, "name": "build", "status": "queued", "labels": []string{"jobvm"}, "created_at": "2026-12-05T08:00:00Z"}}}
	case r.URL.Query().Get("status") == "in_progress":
		v = map[string]any{"workflow_runs": []any{}}
	}
	b, _ := json.Marshal(v)
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(b)), Request: r}, nil
}

const statusVMs = "https://compute.googleapis.com/compute/v1/projects/acme-ci-123/aggregated/instances"

// statusFake is an install with four task queues, one task in each, and
// one VM.
func statusFake() *fakeAPI {
	f := newFakeAPI()
	f.get[statusVMs] = map[string]any{"items": map[string]any{"zones/us-central1-a": map[string]any{"instances": []any{map[string]any{
		"name": "vm1", "status": "RUNNING", "zone": "zones/us-central1-a", "machineType": "zones/us-central1-a/machineTypes/n2d-standard-2",
		"creationTimestamp": "2026-12-05T08:00:00Z",
		"labels":            map[string]any{"jobvm": "runner", "jobvm-install": "ci", "jobvm-owner": "acme", "jobvm-repo": "a", "jobvm-workflow": "ci"}}}}}}
	q := "projects/acme-ci-123/locations/us-central1/queues/"
	var names []string
	for i := range 4 {
		n := fmt.Sprintf("%sq%d", q, i)
		names = append(names, n)
		f.get["https://cloudtasks.googleapis.com/v2/"+n+"/tasks"] = map[string]any{"tasks": []any{
			map[string]any{"name": fmt.Sprintf("%s/tasks/t%d", n, i), "dispatchCount": i, "createTime": "2026-12-05T08:00:00Z"}}}
	}
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services/ci-controller"] = map[string]any{
		"name": "projects/acme-ci-123/locations/us-central1/services/ci-controller",
		"template": map[string]any{"containers": []any{map[string]any{"image": "img", "env": []any{
			map[string]any{"name": "JOBVM_TASKS_QUEUE", "value": strings.Join(names, ",")}}}}}}
	return f
}

// slowStatus prints the status of f with slow APIs. It returns the text,
// the time and the error.
func slowStatus(t *testing.T, f *fakeAPI, repos ...string) (out string, took time.Duration, err error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		var b bytes.Buffer
		c := common{provider: "gcp", project: "acme-ci-123", region: "us-central1", name: "ci", repos: repos}
		start := time.Now()
		err = printStatus(context.Background(), &slowAPI{API: f}, &core.GH{BaseURL: "http://gh.test", HTTP: &http.Client{Transport: slowGitHub{}}},
			"tok", c, &b, time.Date(2026, 12, 5, 8, 10, 0, 0, time.UTC))
		out, took = b.String(), time.Since(start)
	})
	return out, took, err
}

const statusText = `jobvm status: acme-ci-123/us-central1
Console: off. To turn it on: enable_console = true in main.tf, then apply
VMs: 1
vm1 RUNNING
  acme/a ci
  n2d-standard-2 on-demand 10m us-central1-a
Tasks in the 4 task queues of ci: 4
  t0 tries 0 age 10m
  t1 tries 1 age 10m
  t2 tries 2 age 10m
  t3 tries 3 age 10m
Queued jobs in acme/a: 1
  11 build, 10m
    jobvm
Queued jobs in acme/b: 1
  11 build, 10m
    jobvm
`

// jobvm status reads its parts at the same time and prints them in the
// same order: 1 s for the service and the VMs, then 3 s for the slowest
// part (three GitHub calls). One after the other it takes 12 s.
func TestStatusParallel(t *testing.T) {
	out, took, err := slowStatus(t, statusFake(), "acme/a", "acme/b")
	if err != nil || out != statusText {
		t.Errorf("err %v, output:\n%s", err, out)
	}
	if took > 4*time.Second {
		t.Errorf("took %s, want 4s", took)
	}
}

// A part that fails does not hide the other parts.
func TestStatusOnePartFails(t *testing.T) {
	denied := &gcpdoctor.HTTPError{Code: 403, Msg: "denied"}
	f := statusFake()
	f.get[statusVMs] = denied
	out, _, err := slowStatus(t, f, "acme/a", "acme/b")
	if err == nil || err.Error() != "list VMs: HTTP 403: denied" {
		t.Errorf("error %v", err)
	}
	_, rest, _ := strings.Cut(statusText, "us-central1-a\n")
	if want := "jobvm status: acme-ci-123/us-central1\nConsole: off. To turn it on: enable_console = true in main.tf, then apply\nVMs: not read\n" + rest; out != want {
		t.Errorf("no right for the VMs:\n%s", out)
	}

	f = statusFake()
	f.get["https://cloudtasks.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/queues/q1/tasks"] = denied
	out, _, err = slowStatus(t, f, "acme/bad", "acme/b")
	want := strings.Replace(statusText, "Tasks in the 4 task queues of ci: 4\n", "tasks: q1: HTTP 403: denied\nTasks in the other 3 task queues of ci: 3\n", 1)
	want = strings.Replace(want, "  t1 tries 1 age 10m\n", "", 1)
	want = strings.Replace(want, "Queued jobs in acme/a: 1\n  11 build, 10m\n    jobvm\n", "acme/bad: ", 1)
	head, tail, _ := strings.Cut(want, "acme/bad: ")
	if err != nil || !strings.HasPrefix(out, head+"acme/bad: ") || !strings.HasSuffix(out, "Queued jobs in acme/bad: 0\n"+tail) {
		t.Errorf("err %v, output:\n%s", err, out)
	}

	// All queues fail: only the errors.
	f = statusFake()
	for i := range 4 {
		f.get[fmt.Sprintf("https://cloudtasks.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/queues/q%d/tasks", i)] = denied
	}
	if out, _, _ = slowStatus(t, f); strings.Contains(out, "Tasks in the") || strings.Count(out, "tasks: q") != 4 {
		t.Errorf("no queue readable:\n%s", out)
	}
}

// No permission to read the controller service: the state of the console
// is not known. The status must not say "off".
func TestStatusServiceNotRead(t *testing.T) {
	f := statusFake()
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services/ci-controller"] = &gcpdoctor.HTTPError{Code: 403, Msg: "denied"}
	const reason = "controller service ci-controller: HTTP 403: denied"
	out, _, err := slowStatus(t, f)
	want := "jobvm status: acme-ci-123/us-central1\nConsole: not read (" + reason + ")\nVMs: 1\n"
	if err != nil || !strings.HasPrefix(out, want) {
		t.Errorf("error %v, output:\n%s", err, out)
	}

	r, err := readStatus(t.Context(), f, nil, "", common{provider: "gcp", project: "acme-ci-123", region: "us-central1", name: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`"console_error":"` + reason + `"`, `"name":"vm1"`} {
		if !strings.Contains(string(b), w) {
			t.Errorf("no %s in %s", w, b)
		}
	}

	// The console is off: no error.
	if r, err = readStatus(t.Context(), statusFake(), nil, "", common{provider: "gcp", project: "acme-ci-123", region: "us-central1", name: "ci"}); err != nil {
		t.Fatal(err)
	}
	if b, _ = json.Marshal(r); strings.Contains(string(b), "_error") {
		t.Errorf("console off: %s", b)
	}
}

// A zone that does not answer: the list has the other VMs, and the text and
// the JSON name the zone. The old fields stay. A zone of another region is
// not in the status.
func TestStatusSilentZone(t *testing.T) {
	f := statusFake()
	f.get[statusVMs].(map[string]any)["unreachables"] = []any{"https://www.googleapis.com/compute/v1/projects/acme-ci-123/zones/us-central1-b", "zones/us-east1-b"}
	out, _, err := slowStatus(t, f)
	if err != nil || !strings.Contains(out, "VMs: 1\n  The list is not complete: no answer from us-central1-b.\n  A VM there can exist and run its job. Run jobvm status again later.\nvm1 RUNNING\n") {
		t.Errorf("error %v, output:\n%s", err, out)
	}
	c := common{provider: "gcp", project: "acme-ci-123", region: "us-central1", name: "ci"}
	r, err := readStatus(t.Context(), f, nil, "", c)
	b, _ := json.Marshal(r)
	if err != nil || !strings.Contains(string(b), `"vms_silent_zones":["us-central1-b"]`) || !strings.Contains(string(b), `"vms":[{"name":"vm1"`) || strings.Contains(string(b), "vms_error") {
		t.Errorf("%v: %s", err, b)
	}
	if r, err = readStatus(t.Context(), statusFake(), nil, "", c); err != nil || r.VMsSilentZones != nil {
		t.Errorf("all zones answer: %v %v", r.VMsSilentZones, err)
	}
}
