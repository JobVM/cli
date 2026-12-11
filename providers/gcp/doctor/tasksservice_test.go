// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

const tasksURL = "https://jobvm-tasks-1.us-central1.run.app"

// tasksFake is a healthy install with the tasks service. mod changes the
// tasks service before the fake stores it.
func tasksFake(t *testing.T, mod func(svc map[string]any)) (*fakeAPI, *Checker) {
	t.Helper()
	srv := statusServer(t, 200)
	f := healthy(srv.URL, map[string]any{"name": "JOBVM_TASKS_URL", "value": tasksURL})
	svc := map[string]any{
		"name": "jobvm-tasks", "uri": tasksURL, "urls": []string{tasksURL},
		"latestReadyRevision": "projects/p1/locations/us-central1/services/jobvm-tasks/revisions/t1",
		"terminalCondition":   map[string]any{"state": "CONDITION_SUCCEEDED"},
		"ingress":             "INGRESS_TRAFFIC_INTERNAL_ONLY",
		"customAudiences":     []string{srv.URL},
		"template": map[string]any{"serviceAccount": ctlSA,
			"containers": []any{map[string]any{"image": "reg/controller:dev", "env": []any{
				map[string]any{"name": "JOBVM_ROLE", "value": "tasks"},
				map[string]any{"name": "JOBVM_SERVICE_URL", "value": srv.URL}}}}},
	}
	if mod != nil {
		mod(svc)
	}
	f.set("GET", runAPI+"projects/p1/locations/us-central1/services/jobvm-tasks", svc)
	f.set("POST", runAPI+"projects/p1/locations/us-central1/services/jobvm-tasks:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/run.invoker", "members": []string{"serviceAccount:" + ctlSA}}}})
	f.set("GET", schedulerAPI+"projects/p1/locations/us-central1/jobs/jobvm-janitor", map[string]any{
		"state": "ENABLED", "schedule": "*/10 * * * *", "lastAttemptTime": ts(4 * time.Minute),
		"httpTarget": map[string]any{"uri": tasksURL + "/tasks/janitor"}})
	return f, checker(t, f, srv, nil)
}

func TestTasksServiceHealthy(t *testing.T) {
	_, c := tasksFake(t, nil)
	want(t, runCheck(t, c, "gcp.tasks-service"), provider.Pass, "the tasks go to it")
	// The janitor check accepts the tasks service URL.
	want(t, runCheck(t, c, "gcp.janitor"), provider.Pass, "")
}

func TestTasksServiceOnlyWithTasksURL(t *testing.T) {
	srv := statusServer(t, 200)
	c := checker(t, healthy(srv.URL), srv, nil)
	for _, ch := range c.Checks() {
		if ch.ID == "gcp.tasks-service" {
			t.Fatal("an install without JOBVM_TASKS_URL has no gcp.tasks-service check")
		}
	}
}

func TestTasksServiceProblems(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(svc map[string]any)
		iam  []string
		st   provider.Status
		sub  string
	}{
		{"other image", func(s map[string]any) {
			s["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "reg/controller:old"
		}, nil, provider.Fail, "image controller:old"},
		{"no role", func(s map[string]any) {
			s["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)["env"] = []any{}
		}, nil, provider.Fail, "JOBVM_ROLE"},
		{"wrong URL", func(s map[string]any) { s["uri"], s["urls"] = "https://other", []string{"https://other"} }, nil, provider.Fail, "not a URL of jobvm-tasks"},
		{"no audience", func(s map[string]any) { delete(s, "customAudiences") }, nil, provider.Fail, "custom audiences"},
		{"IAM check off", func(s map[string]any) { s["invokerIamDisabled"] = true }, nil, provider.Warn, "invoker IAM check is off"},
		{"no invoker grant", nil, []string{"serviceAccount:other@p1.iam.gserviceaccount.com"}, provider.Fail, "has no roles/run.invoker"},
		{"public", nil, []string{"serviceAccount:" + ctlSA, "allUsers"}, provider.Fail, "allUsers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := tasksFake(t, tc.mod)
			if tc.iam != nil {
				f.set("POST", runAPI+"projects/p1/locations/us-central1/services/jobvm-tasks:getIamPolicy", map[string]any{"bindings": []any{
					map[string]any{"role": "roles/run.invoker", "members": tc.iam}}})
			}
			want(t, runCheck(t, c, "gcp.tasks-service"), tc.st, tc.sub)
		})
	}
}

func TestTasksServiceMissing(t *testing.T) {
	f, c := tasksFake(t, nil)
	delete(f.resp, "GET "+runAPI+"projects/p1/locations/us-central1/services/jobvm-tasks")
	want(t, runCheck(t, c, "gcp.tasks-service"), provider.Fail, "not found")
}

func TestTasksServiceJanitorURL(t *testing.T) {
	f, c := tasksFake(t, nil)
	f.set("GET", schedulerAPI+"projects/p1/locations/us-central1/jobs/jobvm-janitor", map[string]any{
		"state": "ENABLED", "lastAttemptTime": ts(4 * time.Minute), "httpTarget": map[string]any{"uri": "https://x/tasks/janitor"}})
	want(t, runCheck(t, c, "gcp.tasks-service"), provider.Warn, "not the tasks service")
}
