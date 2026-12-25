// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func consoleAPIFake(env []any) *fakeAPI {
	f := newFakeAPI()
	f.get[computeAPI+"projects/acme-ci-123/aggregated/instances"] = map[string]any{"items": map[string]any{"zones/us-central1-a": map[string]any{
		"instances": []any{map[string]any{"name": "ci-9", "zone": "zones/us-central1-a", "status": "RUNNING", "creationTimestamp": "2026-12-05T08:00:00Z",
			"machineType": "zones/us-central1-a/machineTypes/c3d-standard-8",
			"labels":      map[string]any{"jobvm": "runner", "jobvm-install": "ci", "jobvm-owner": "acme", "jobvm-repo": "app", "jobvm-workflow": "test"}}}}}}
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services/ci-controller"] = map[string]any{
		"name": "projects/acme-ci-123/locations/us-central1/services/ci-controller", "uri": "https://ci.example.run.app",
		"template": map[string]any{"containers": []any{map[string]any{"image": "img", "env": env}}}}
	return f
}

// jobvm status names the console and how to sign in. It has no token.
func TestStatusConsole(t *testing.T) {
	secret := []any{map[string]any{"name": "JOBVM_CONSOLE_TOKEN", "valueSource": map[string]any{"secretKeyRef": map[string]any{"secret": "ci-console-token", "version": "latest"}}}}
	for _, c := range []struct {
		env  []any
		want []string
	}{
		{secret, []string{"Console: https://ci.example.run.app/console", "the token of the secret ci-console-token. To open it: jobvm console --project acme-ci-123 --name ci"}},
		{[]any{map[string]any{"name": "JOBVM_CONSOLE_IAP_URL", "value": "https://iap.example.run.app"}}, []string{"Console: https://iap.example.run.app/console", "your Google account"}},
		{nil, []string{"Console: off", "enable_console = true"}},
	} {
		var out bytes.Buffer
		if err := printStatus(t.Context(), consoleAPIFake(c.env), nil, "", common{provider: "gcp", project: "acme-ci-123", region: "us-central1", name: "ci"}, &out, time.Now()); err != nil {
			t.Fatal(err)
		}
		for _, w := range c.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("no %q in:\n%s", w, out.String())
			}
		}
	}
	if !strings.Contains(usage, "Console:") {
		t.Error("the help does not name the console")
	}
}

func TestStatusJSON(t *testing.T) {
	if h := cliHelp(t, []string{"status", "-h"}); !strings.Contains(h, "--json") {
		t.Fatalf("no --json:\n%s", h)
	}
	r, err := readStatus(t.Context(), consoleAPIFake(nil), nil, "", common{provider: "gcp", project: "acme-ci-123", region: "us-central1", name: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	for _, w := range []string{`"install":"ci"`, `"name":"ci-9"`, `"repo":"acme/app"`, `"machine_type":"c3d-standard-8"`, `"spot":false`, `"tasks":[]`, `"queued_jobs":[]`} {
		if !strings.Contains(string(b), w) {
			t.Errorf("no %s in %s", w, b)
		}
	}
}

// --since has the same form in each command.
func TestLogsSinceDays(t *testing.T) {
	recordActions(t)
	var out bytes.Buffer
	_, err := run(t.Context(), []string{"logs", "99", "--project", "acme-ci-123", "--since", "7d"}, &out)
	if err != nil && strings.Contains(err.Error(), "since") {
		t.Errorf("logs --since 7d: %v", err)
	}
	_, err = run(t.Context(), []string{"logs", "99", "--project", "acme-ci-123", "--since", "yesterday"}, &out)
	if err == nil || !strings.HasPrefix(err.Error(), `--since "yesterday": want a number of days`) {
		t.Errorf("a wrong value: %v", err)
	}
}
