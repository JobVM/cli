// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// quotaFakeAPI answers the quota reads by URL prefix and records PATCH calls.
type quotaFakeAPI struct {
	get     map[string]any
	patches []string
	bodies  []map[string]any
}

func (f *quotaFakeAPI) Get(_ context.Context, u string, out any) error {
	base, _, _ := strings.Cut(u, "?")
	v, ok := f.get[base]
	if !ok {
		return &gcpdoctor.HTTPError{Code: 404, Msg: "fake: " + base}
	}
	b, _ := json.Marshal(v)
	return json.Unmarshal(b, out)
}

func (f *quotaFakeAPI) Post(context.Context, string, any, any) error {
	return &gcpdoctor.HTTPError{Code: 404, Msg: "fake: no POST"}
}

func (f *quotaFakeAPI) Patch(_ context.Context, u string, in, _ any) error {
	f.patches = append(f.patches, u)
	f.bodies = append(f.bodies, in.(map[string]any))
	return nil
}

// newQuotaFake: N2D 16 of which 0 used, C4A 24, Hyperdisk 500, one denied request.
func newQuotaFake() *quotaFakeAPI {
	c := "https://compute.googleapis.com/compute/v1/projects/proj-p1"
	q := "https://cloudquotas.googleapis.com/v1/projects/proj-p1/locations/global/"
	return &quotaFakeAPI{get: map[string]any{
		c + "/regions/us-central1": map[string]any{"quotas": []any{
			map[string]any{"metric": "N2D_CPUS", "limit": 16, "usage": 0},
			map[string]any{"metric": "PREEMPTIBLE_CPUS", "limit": 0},
			map[string]any{"metric": "INSTANCES", "limit": 24, "usage": 0},
			map[string]any{"metric": "SSD_TOTAL_GB", "limit": 2048, "usage": 0}}},
		c: map[string]any{"quotas": []any{map[string]any{"metric": "CPUS_ALL_REGIONS", "limit": 96, "usage": 0}}},
		q + "services/compute.googleapis.com/quotaInfos/CPUS-PER-VM-FAMILY-per-project-region": map[string]any{"dimensionsInfos": []any{
			map[string]any{"dimensions": map[string]any{"region": "us-central1", "vm_family": "C4A"}, "details": map[string]any{"value": "24"}}}},
		q + "services/compute.googleapis.com/quotaInfos/HDB-TOTAL-GB-per-project-region": map[string]any{"dimensionsInfos": []any{
			map[string]any{"dimensions": map[string]any{"region": "us-central1"}, "details": map[string]any{"value": "500"}}}},
		q + "quotaPreferences": map[string]any{"quotaPreferences": []any{map[string]any{
			"name": "projects/proj-p1/locations/global/quotaPreferences/jobvm-n2d", "service": "compute.googleapis.com",
			"quotaId": "N2D-CPUS-per-project-region", "dimensions": map[string]any{"region": "us-central1"},
			"quotaConfig": map[string]any{"preferredValue": "64", "grantedValue": "16", "stateDetail": "Quota request denied"},
			"updateTime":  "2026-11-21T08:35:52Z"}}},
	}}
}

func withQuotaFake(t *testing.T, f *quotaFakeAPI, input string) {
	t.Helper()
	oldAPI, oldIn, oldAcct, oldNow := newQuotaAPI, stdin, gcloudAccount, quotaNow
	t.Cleanup(func() { newQuotaAPI, stdin, gcloudAccount, quotaNow = oldAPI, oldIn, oldAcct, oldNow })
	newQuotaAPI = func(context.Context, string) (quotaAPI, error) { return f, nil }
	stdin = strings.NewReader(input)
	gcloudAccount = func(context.Context) string { return "me@example.com" }
	quotaNow = func() time.Time { return time.Date(2026, 11, 21, 12, 35, 52, 0, time.UTC) }
}

func TestQuotaPlan(t *testing.T) {
	f := newQuotaFake()
	withQuotaFake(t, f, "")
	var b bytes.Buffer
	code, err := run(context.Background(), []string{"quota", "plan", "--project", "proj-p1", "--vm-cpus", "4", "--families", "n2d,c4a"}, &b)
	if code != 0 || err != nil {
		t.Fatalf("code %d err %v\n%s", code, err, b.String())
	}
	out := b.String()
	for _, s := range []string{
		"default x64 job: n2d-standard-4",
		"N2D vCPUs, us-central1",
		"N2D vCPUs, us-central1: 16 -> 40 vCPU (update of request jobvm-n2d)",
		"gcloud quotas preferences update jobvm-n2d --project=proj-p1 --service=compute.googleapis.com --quota-id=N2D-CPUS-per-project-region --preferred-value=40 --dimensions=region=us-central1",
		"--quota-id=CPUS-PER-VM-FAMILY-per-project-region --preferred-value=40 --dimensions=region=us-central1,vm_family=C4A --preference-id=jobvm-cpus-per-vm-family-c4a-us-central1",
		"--quota-id=HDB-TOTAL-GB-per-project-region --preferred-value=750",
		"--email=YOUR_EMAIL",
		"https://console.cloud.google.com/iam-admin/quotas?project=proj-p1",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("plan lacks %q\n%s", s, out)
		}
	}
	if len(f.patches) != 0 {
		t.Errorf("plan wrote: %v", f.patches)
	}
	b.Reset()
	if code, err := run(context.Background(), []string{"quota", "plan", "--project", "proj-p1", "--families", "n2d,c4a", "--json"}, &b); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	var doc struct {
		Status   string `json:"status"`
		Requests []struct {
			QuotaID string  `json:"quota_id"`
			Value   float64 `json:"value"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(b.Bytes(), &doc); err != nil || doc.Status != "WARN" || len(doc.Requests) != 2 {
		t.Errorf("json: %v %+v\n%s", err, doc, b.String())
	}
}

func TestQuotaRequestConsent(t *testing.T) {
	// No consent: nothing is sent.
	f := newQuotaFake()
	withQuotaFake(t, f, "\nno\n")
	var b bytes.Buffer
	code, err := run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--families", "n2d,c4a"}, &b)
	if code != 1 || err != nil || len(f.patches) != 0 || !strings.Contains(b.String(), "Nothing sent.") {
		t.Errorf("no consent: code %d err %v patches %v\n%s", code, err, f.patches, b.String())
	}
	if !strings.Contains(b.String(), "Type yes to send:") || !strings.Contains(b.String(), "[me@example.com]") {
		t.Errorf("no question:\n%s", b.String())
	}
	// Empty input (EOF) is not consent either.
	f = newQuotaFake()
	withQuotaFake(t, f, "")
	b.Reset()
	if code, _ := run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--families", "n2d,c4a", "--email", "ops@example.com"}, &b); code != 1 || len(f.patches) != 0 {
		t.Errorf("EOF: code %d patches %v", code, f.patches)
	}
	// "yes": the requests go out with the default e-mail (the gcloud account), not validate-only.
	f = newQuotaFake()
	withQuotaFake(t, f, "\nyes\n")
	b.Reset()
	code, err = run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--families", "n2d,c4a", "--only", "N2D-CPUS-per-project-region"}, &b)
	if code != 0 || err != nil || len(f.patches) != 1 {
		t.Fatalf("yes: code %d err %v patches %v\n%s", code, err, f.patches, b.String())
	}
	if strings.Contains(f.patches[0], "validateOnly") || !strings.Contains(f.patches[0], "/quotaPreferences/jobvm-n2d?") ||
		f.bodies[0]["contactEmail"] != "me@example.com" {
		t.Errorf("request: %s %+v", f.patches[0], f.bodies[0])
	}
	if !strings.Contains(b.String(), "SENT N2D vCPUs, us-central1 = 20") || !strings.Contains(b.String(), "next: jobvm quota status --project proj-p1") {
		t.Errorf("output:\n%s", b.String())
	}
}

func TestQuotaRequestYesAndDryRun(t *testing.T) {
	// --yes without --email: Google refuses an increase without a contact
	// e-mail, so the CLI stops before it sends anything.
	f := newQuotaFake()
	withQuotaFake(t, f, "")
	var b bytes.Buffer
	code, err := run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--families", "n2d,c4a", "--yes"}, &b)
	if code != 2 || err == nil || len(f.patches) != 0 {
		t.Fatalf("--yes without --email: code %d err %v patches %v\n%s", code, err, f.patches, b.String())
	}
	// --yes --email: no question; the e-mail is in each request.
	f = newQuotaFake()
	withQuotaFake(t, f, "")
	b.Reset()
	code, err = run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--families", "n2d,c4a", "--yes", "--email", "ops@example.com"}, &b)
	if code != 0 || err != nil || len(f.patches) != 2 || strings.Contains(b.String(), "Type yes") {
		t.Fatalf("--yes: code %d err %v patches %v\n%s", code, err, f.patches, b.String())
	}
	for i, body := range f.bodies {
		if body["contactEmail"] != "ops@example.com" || strings.Contains(f.patches[i], "validateOnly") {
			t.Errorf("--yes request %d: %s %+v", i, f.patches[i], body)
		}
	}
	// --dry-run: validateOnly=true, no question.
	f = newQuotaFake()
	withQuotaFake(t, f, "")
	b.Reset()
	code, err = run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--families", "n2d,c4a", "--dry-run"}, &b)
	if code != 0 || err != nil || len(f.patches) != 2 {
		t.Fatalf("--dry-run: code %d err %v patches %v\n%s", code, err, f.patches, b.String())
	}
	for _, p := range f.patches {
		if !strings.Contains(p, "validateOnly=true") {
			t.Errorf("dry run without validateOnly: %s", p)
		}
	}
	if !strings.Contains(b.String(), "VALID N2D vCPUs, us-central1 = 20") || strings.Contains(b.String(), "Type yes") {
		t.Errorf("dry run output:\n%s", b.String())
	}
	if code, err := run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--families", "n2d,c4a", "--dry-run", "--yes"}, &b); code != 2 || err == nil {
		t.Error("--dry-run with --yes accepted")
	}
}

// --dry-run prints the Cloud Quotas API call of each request; --send
// sends after the confirmation (the default of "request").
func TestQuotaRequestSend(t *testing.T) {
	f := newQuotaFake()
	withQuotaFake(t, f, "")
	var b bytes.Buffer
	if code, err := run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--families", "n2d,c4a", "--dry-run"}, &b); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	if !strings.Contains(b.String(), "API: PATCH https://cloudquotas.googleapis.com/v1/projects/proj-p1/locations/global/quotaPreferences/jobvm-n2d?allowMissing=true") ||
		!strings.Contains(b.String(), `"quotaId":"N2D-CPUS-per-project-region"`) {
		t.Errorf("no API call in the dry run:\n%s", b.String())
	}
	f = newQuotaFake()
	withQuotaFake(t, f, "yes\n")
	b.Reset()
	code, err := run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--families", "n2d,c4a", "--send", "--email", "ops@example.com"}, &b)
	if code != 0 || err != nil || len(f.patches) != 2 || !strings.Contains(b.String(), "Type yes to send:") {
		t.Fatalf("--send: code %d err %v patches %v\n%s", code, err, f.patches, b.String())
	}
	if code, err := run(context.Background(), []string{"quota", "request", "--project", "proj-p1", "--send", "--dry-run"}, &b); code != 2 || err == nil {
		t.Error("--send with --dry-run accepted")
	}
}

func TestQuotaStatus(t *testing.T) {
	f := newQuotaFake()
	withQuotaFake(t, f, "")
	var b bytes.Buffer
	code, err := run(context.Background(), []string{"quota", "status", "--project", "proj-p1"}, &b)
	if code != 0 || err != nil {
		t.Fatal(code, err)
	}
	for _, s := range []string{"1 Compute Engine quota request(s)", "denied", "N2D vCPUs, us-central1", "64", "16", "4h ago", "jobvm-n2d"} {
		if !strings.Contains(b.String(), s) {
			t.Errorf("status lacks %q\n%s", s, b.String())
		}
	}
	if code, err := run(context.Background(), []string{"quota", "nope"}, &b); code != 2 || err == nil {
		t.Error("unknown quota command accepted")
	}
}
