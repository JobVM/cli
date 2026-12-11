// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

const slTarget = "projects/p1/locations/us-central1/services/"

// slFake is an install with two serverless services. svc and tpl are the
// service-level and template maximums of jobvm-sl-1cpu and jobvm-sl-2cpu.
func slFake(t *testing.T, svc, tpl [2]int) (*fakeAPI, *Checker) {
	t.Helper()
	srv := statusServer(t, 200)
	shapes, _ := json.Marshal([]provider.ServerlessShape{
		{Name: "1cpu", Target: slTarget + "jobvm-sl-1cpu", URL: "https://sl-1cpu.run.app", CPU: 1, MemoryGB: 2},
		{Name: "2cpu", Target: slTarget + "jobvm-sl-2cpu", URL: "https://sl-2cpu.run.app", CPU: 2, MemoryGB: 4},
	})
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_SERVERLESS_SHAPES", "value": string(shapes)})
	for i, n := range []string{"jobvm-sl-1cpu", "jobvm-sl-2cpu"} {
		s := map[string]any{"name": slTarget + n, "template": map[string]any{"scaling": map[string]any{"maxInstanceCount": tpl[i]}}}
		if svc[i] > 0 {
			s["scaling"] = map[string]any{"maxInstanceCount": svc[i]}
		}
		f.set("GET", runAPI+slTarget+n, s)
	}
	return f, checker(t, f, srv, nil)
}

func TestServerlessScalingPass(t *testing.T) {
	_, c := slFake(t, [2]int{50, 50}, [2]int{50, 50})
	r := runCheck(t, c, "gcp.serverless-scaling")
	want(t, r, provider.Pass, "2 serverless services")
	if len(r.Details) != 2 || !strings.Contains(r.Details[1], "jobvm-sl-2cpu: service-level maximum 50, template maximum 50, 2 vCPU") {
		t.Errorf("details %q", r.Details)
	}
	// No service-level value: only the template limits.
	_, c = slFake(t, [2]int{0, 0}, [2]int{50, 50})
	want(t, runCheck(t, c, "gcp.serverless-scaling"), provider.Pass, "")
}

// Bug 36: the values of the test install (2026-11-29).
func TestServerlessScalingLowServiceMax(t *testing.T) {
	_, c := slFake(t, [2]int{20, 10}, [2]int{50, 50})
	r := runCheck(t, c, "gcp.serverless-scaling")
	want(t, r, provider.Warn, "2 of 2 serverless services have a service-level maximum below the template maximum")
	if !strings.Contains(r.Fix, "serverless_max_instances") || !strings.Contains(r.Fix, "quota") {
		t.Errorf("fix %q", r.Fix)
	}
	if len(r.Details) != 2 || !strings.Contains(r.Details[0], "at most 20 jobs of this shape run at the same time, not 50") {
		t.Errorf("details %q", r.Details)
	}
}

func TestServerlessScalingMissing(t *testing.T) {
	f, c := slFake(t, [2]int{50, 50}, [2]int{50, 50})
	f.set("GET", runAPI+slTarget+"jobvm-sl-2cpu", &HTTPError{Code: 404, Msg: "not found"})
	want(t, runCheck(t, c, "gcp.serverless-scaling"), provider.Fail, "1 of 2 serverless services not found")
}

// The check exists only with service targets.
func TestServerlessScalingOnlyWithServices(t *testing.T) {
	srv := statusServer(t, 200)
	for _, env := range [][]map[string]any{
		nil,
		{{"name": "JOBVM_SERVERLESS_SHAPES", "value": `[{"name":"1cpu","target":"projects/p1/locations/us-central1/jobs/jobvm-sl-1cpu","cpu":1,"memory_gb":2}]`}},
	} {
		c := checker(t, healthy(srv.URL, env...), srv, nil)
		for _, ch := range c.Checks() {
			if ch.ID == "gcp.serverless-scaling" {
				t.Fatalf("env %v: no service target, but the check exists", env)
			}
		}
	}
}

// A service-level minimum above 0: a WARN when the pre-scale is off (only
// the pre-scale sets it), a detail when it is on.
func TestServerlessScalingWarmFloor(t *testing.T) {
	srv := statusServer(t, 200)
	shapes, _ := json.Marshal([]provider.ServerlessShape{
		{Name: "1cpu", Target: slTarget + "jobvm-sl-1cpu", URL: "https://sl-1cpu.run.app", CPU: 1, MemoryGB: 2},
	})
	for _, on := range []bool{false, true} {
		env := []map[string]any{{"name": "JOBVM_SERVERLESS_SHAPES", "value": string(shapes)}}
		if on {
			env = append(env, map[string]any{"name": "JOBVM_SERVERLESS_PRESCALE", "value": "true"})
		}
		f := healthy(srv.URL, env...)
		f.set("GET", runAPI+slTarget+"jobvm-sl-1cpu", map[string]any{
			"scaling":  map[string]any{"minInstanceCount": 30, "maxInstanceCount": 50},
			"template": map[string]any{"scaling": map[string]any{"maxInstanceCount": 50}},
		})
		r := runCheck(t, checker(t, f, srv, nil), "gcp.serverless-scaling")
		if !on {
			want(t, r, provider.Warn, "1 of 1 serverless services have a service-level minimum above 0, and serverless_prescale is off")
			if !strings.Contains(r.Fix, "--min 0") {
				t.Errorf("fix %q", r.Fix)
			}
			continue
		}
		want(t, r, provider.Pass, "")
		if len(r.Details) != 1 || !strings.Contains(r.Details[0], "service-level minimum 30") {
			t.Errorf("details %q", r.Details)
		}
	}
}

// Two warm services and one service with a low maximum: the fix has one
// command for each warm service, with the project and the region of its
// target, and a warm service with a low maximum gets the two WARNs.
func TestServerlessScalingWarmAndLow(t *testing.T) {
	srv := statusServer(t, 200)
	shapes, _ := json.Marshal([]provider.ServerlessShape{
		{Name: "1cpu", Target: slTarget + "jobvm-sl-1cpu", URL: "https://sl-1cpu.run.app", CPU: 1, MemoryGB: 2},
		{Name: "2cpu", Target: slTarget + "jobvm-sl-2cpu", URL: "https://sl-2cpu.run.app", CPU: 2, MemoryGB: 4},
		{Name: "4cpu", Target: slTarget + "jobvm-sl-4cpu", URL: "https://sl-4cpu.run.app", CPU: 4, MemoryGB: 8},
	})
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_SERVERLESS_SHAPES", "value": string(shapes)})
	for n, sc := range map[string]map[string]any{
		"jobvm-sl-1cpu": {"minInstanceCount": 10, "maxInstanceCount": 50},
		"jobvm-sl-2cpu": {"minInstanceCount": 20, "maxInstanceCount": 10},
		"jobvm-sl-4cpu": {"maxInstanceCount": 50},
	} {
		f.set("GET", runAPI+slTarget+n, map[string]any{
			"scaling":  sc,
			"template": map[string]any{"scaling": map[string]any{"maxInstanceCount": 50}},
		})
	}
	r := runCheck(t, checker(t, f, srv, nil), "gcp.serverless-scaling")
	want(t, r, provider.Warn, "1 of 3 serverless services have a service-level maximum below the template maximum")
	for _, s := range []string{
		"gcloud run services update jobvm-sl-1cpu --project p1 --region us-central1 --min 0",
		"gcloud run services update jobvm-sl-2cpu --project p1 --region us-central1 --min 0",
		"serverless_max_instances",
	} {
		if !strings.Contains(r.Fix, s) {
			t.Errorf("fix %q: no %q", r.Fix, s)
		}
	}
	if strings.Contains(r.Fix, "jobvm-sl-4cpu") || strings.Contains(r.Fix, "REGION") {
		t.Errorf("fix %q", r.Fix)
	}
	if len(r.Details) != 3 {
		t.Fatalf("details %q", r.Details)
	}
	d := r.Details[1]
	if !strings.Contains(d, "serverless_prescale is off") || !strings.Contains(d, "at most 10 jobs of this shape run at the same time, not 50") {
		t.Errorf("details[1] %q: want the two WARNs", d)
	}
	if strings.Contains(r.Details[2], "at most") || strings.Contains(r.Details[2], "minimum") {
		t.Errorf("details[2] %q", r.Details[2])
	}
}
