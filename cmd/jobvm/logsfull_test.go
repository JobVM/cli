// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
)

func TestParseTarget(t *testing.T) {
	cases := []struct {
		arg                string
		job, run, repo, vm string
	}{
		{"137044816870", "137044816870", "", "", "jobvm-137044816870"},
		{"https://github.com/JobVM/e2e/actions/runs/44969069355/job/137044816870", "137044816870", "44969069355", "JobVM/e2e", "jobvm-137044816870"},
		{"jobvm-137044816870-a2", "137044816870", "", "", "jobvm-137044816870-a2"},
		{"jobvm-p-small-a1b2c3", "", "", "", "jobvm-p-small-a1b2c3"},
	}
	for _, c := range cases {
		got, err := parseTarget("jobvm", c.arg)
		if err != nil {
			t.Fatalf("%s: %v", c.arg, err)
		}
		if got.JobID != c.job || got.RunID != c.run || got.Repo != c.repo || got.VM != c.vm {
			t.Errorf("%s: got %+v", c.arg, got)
		}
	}
	for _, bad := range []string{"https://example.com/x", "Bad_Name", "a b"} {
		if _, err := parseTarget("jobvm", bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

// TestControllerFilterJobID: the events write the job as job_id. After
// a swap, a cache.op event of the job names the VM of another job, so
// the filter of the controller entries must match job_id too.
func TestControllerFilterJobID(t *testing.T) {
	tgt, _ := parseTarget("jobvm", "137044816870")
	f := controllerFilter("jobvm", tgt, "2026-11-28T00:00:00Z")
	if !strings.Contains(f, `jsonPayload.job_id="137044816870"`) || !strings.Contains(f, "jsonPayload.job=137044816870") {
		t.Errorf("filter %s", f)
	}
	// Only the services of the install, with the scale set listener.
	const services = `AND resource.labels.service_name=("ci-two-controller" OR "ci-two-tasks" OR "ci-two-console" OR "ci-two-listener") AND`
	if f := controllerFilter("ci-two", tgt, "2026-11-28T00:00:00Z"); !strings.Contains(f, services) {
		t.Errorf("no %s in %s", services, f)
	}
	pool, _ := parseTarget("jobvm", "jobvm-p-small-a1b2c3")
	if f := controllerFilter("jobvm", pool, "2026-11-28T00:00:00Z"); strings.Contains(f, "job_id") {
		t.Errorf("pool VM filter %s", f)
	}
	for id, want := range map[string]string{"555": ` OR jsonPayload.job_id="555"`, "": "", "p-small": "", "0": ""} {
		if got := jobIDClause(id); got != want {
			t.Errorf("jobIDClause(%q) = %q, want %q", id, got, want)
		}
	}
}

// The seeded secrets. None of them may be in the archive.
var seeds = []string{
	"SEEDJIT",                             // jobvm-jit-config
	"SEEDS3SECRET",                        // jobvm-cache-s3-secret-key
	"SEEDS3ACCESS",                        // jobvm-cache-s3-access-key
	"SEEDENVVALUE",                        // jobvm-env (job env values)
	"SEEDPROXYPASS",                       // a password in a proxy URL
	"SEEDUNKNOWN",                         // a key that is not on the allow list
	"SEEDOTLPHDR",                         // jobvm-otel-headers-secret
	"ghs_SEEDTOKEN0123456789abcdefABCDEF", // a GitHub token in the serial console
	"SEEDPEMBODY",                         // a private key in a VM log line
	"SEEDCTLTOKEN",                        // token= in a controller error
	"SEEDSIGNATURE",                       // a signed URL
	"SEEDBEARER0123456789",                // a bearer token in the doctor output
	"eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJTRUVEIn0.SEEDJWTSIGNATURExx", // a JWT
}

func seededFake(t *testing.T) *fakeAPI {
	f := newFakeAPI()
	jit := strings.Repeat("SEEDJIT", 60) // a long base64-like value
	f.get[computeAPI+"projects/p1/aggregated/instances"] = map[string]any{"items": map[string]any{
		"zones/us-central1-a": map[string]any{"instances": []any{map[string]any{
			"name": "jobvm-555", "zone": "https://x/zones/us-central1-a", "status": "RUNNING"}}}}}
	f.get[computeAPI+"projects/p1/zones/us-central1-a/instances/jobvm-555"] = map[string]any{
		"name": "jobvm-555", "status": "RUNNING", "machineType": "zones/us-central1-a/machineTypes/t2d-standard-2",
		"labels": map[string]any{"jobvm": "runner", "jobvm-install": "jobvm"},
		"metadata": map[string]any{"fingerprint": "abc", "items": []any{
			map[string]any{"key": "jobvm-jit-config", "value": jit},
			map[string]any{"key": "jobvm-cache-s3-secret-key", "value": "SEEDS3SECRET"},
			map[string]any{"key": "jobvm-cache-s3-access-key", "value": "SEEDS3ACCESS"},
			map[string]any{"key": "jobvm-env", "value": "API_TOKEN=SEEDENVVALUE"},
			map[string]any{"key": "jobvm-http-proxy", "value": "http://user:SEEDPROXYPASS@10.0.0.5:3128"},
			map[string]any{"key": "custom-thing", "value": "SEEDUNKNOWN"},
			map[string]any{"key": "jobvm-otel-headers-secret", "value": "projects/p1/secrets/SEEDOTLPHDR/versions/latest"},
			map[string]any{"key": "jobvm-otel-endpoint", "value": "https://otel:SEEDPROXYPASS@collector.example.com"},
			map[string]any{"key": "startup-script", "value": "#!/bin/bash\necho agent"},
			map[string]any{"key": "jobvm-repo", "value": "acme/app"},
			map[string]any{"key": "jobvm-version", "value": "0.1.0"},
			map[string]any{"key": "jobvm-cache-job", "value": "556/9001"},
		}}}
	f.get[computeAPI+"projects/p1/zones/us-central1-a/instances/jobvm-555/serialPort"] = map[string]any{"contents": strings.Join([]string{
		"2026-11-22T00:57:40Z jobvm-agent: boot: 4.1s since kernel start",
		"2026-11-22T00:57:41Z jobvm-agent: agent: jobvm 0.1.0",
		"2026-11-22T00:57:42Z jobvm-agent: debug GITHUB_TOKEN ghs_SEEDTOKEN0123456789abcdefABCDEF",
		"2026-11-22T00:57:43Z jobvm-cache[812]: level=INFO msg=listen addr=127.0.0.1:7979",
		"2026-11-22T00:57:44Z jobvm-agent: otel: jobvm-otelcol started",
		"curl -H 'Authorization: Bearer SEEDBEARER0123456789' https://x",
	}, "\n")}
	f.logs[`labels.instance_name="jobvm-555"`] = []map[string]any{
		{"timestamp": "2026-11-22T00:57:45Z", "severity": "INFO", "logName": "projects/p1/logs/google_metadata_script_runner",
			"jsonPayload": map[string]any{"message": "startup-script: -----BEGIN RSA PRIVATE KEY-----\nSEEDPEMBODY\n-----END RSA PRIVATE KEY-----"}},
		{"timestamp": "2026-11-22T00:57:46Z", "severity": "INFO", "logName": "projects/p1/logs/google_metadata_script_runner",
			"jsonPayload": map[string]any{"message": "startup-script: jobvm-agent: cache: bundle version 0.0.9, controller 0.1.0"}},
	}
	f.logs[`resource.type="cloud_run_revision"`] = []map[string]any{
		{"timestamp": "2026-11-22T00:57:56Z", "severity": "INFO", "logName": "projects/p1/logs/run.googleapis.com%2Fstdout",
			"jsonPayload": map[string]any{"message": "launch: done", "job": 555, "repo": "acme/app", "zone": "us-central1-a",
				"job_url": "https://github.com/acme/app/actions/runs/9/job/555"}},
		{"timestamp": "2026-11-22T00:57:50Z", "severity": "WARNING", "logName": "projects/p1/logs/run.googleapis.com%2Fstderr",
			"jsonPayload": map[string]any{"message": "no capacity, try next", "name": "jobvm-555", "zone": "us-central1-b",
				"err": "googleapi: token=SEEDCTLTOKEN https://storage.googleapis.com/b/o?X-Goog-Signature=SEEDSIGNATURE&x=1"}},
		{"timestamp": "2026-11-22T00:57:30Z", "severity": "INFO", "logName": "projects/p1/logs/run.googleapis.com%2Fstdout",
			"jsonPayload": map[string]any{"message": "webhook: task queued", "job": 555, "action": "queued", "repo": "acme/app",
				"jwt": "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJTRUVEIn0.SEEDJWTSIGNATURExx"}},
	}
	return f
}

func readArchive(t *testing.T, path string) map[string]string {
	t.Helper()
	fh, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	gz, err := gzip.NewReader(fh)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	files := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		files[h.Name] = string(b)
	}
	return files
}

func TestLogsFullNoSecrets(t *testing.T) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/actions/jobs/555" {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"id": 555, "status": "completed", "conclusion": "failure",
			"runner_name": "jobvm-555", "steps": []any{map[string]any{"name": "build", "conclusion": "failure"}},
			"secret_field_not_kept": "SEEDUNKNOWN"})
	}))
	defer gh.Close()
	d := fullDeps{
		API: seededFake(t), GH: &core.GH{BaseURL: gh.URL}, Token: "gho_operatortoken0123456789abcdef",
		Doctor: func(context.Context) ([]byte, error) {
			return []byte(`{"ok":true,"checks":[{"id":"gcp.versions","status":"PASS","reason":"Authorization: Bearer SEEDBEARER0123456789"}]}`), nil
		},
		Now: time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC),
	}
	c := common{project: "p1", region: "us-central1", name: "jobvm", provider: "gcp"}
	tgt, _ := parseTarget("jobvm", "555")
	path := filepath.Join(t.TempDir(), "out.tar.gz")
	if _, err := writeFullLogs(context.Background(), d, c, tgt, 24*time.Hour, path); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("archive mode %v, want 0600", st.Mode().Perm())
	}
	files := readArchive(t, path)
	for _, want := range []string{"summary.txt", "controller.jsonl", "launch.json", "vm/jobvm-555/instance.json",
		"vm/jobvm-555/metadata.json", "vm/jobvm-555/serial.log", "vm/jobvm-555/cloud-logging.jsonl",
		"cache.log", "collector.log", "github-job.json", "doctor.json"} {
		if _, ok := files[want]; !ok {
			t.Errorf("no %s in the archive (files: %v)", want, keys(files))
		}
	}
	for name, body := range files {
		for _, s := range seeds {
			if strings.Contains(body, s) {
				t.Errorf("%s holds the seeded secret %q", name, s)
			}
		}
		if strings.Contains(body, "gho_operatortoken") {
			t.Errorf("%s holds the operator token", name)
		}
	}
	// The allowed values and the facts are there.
	md := files["vm/jobvm-555/metadata.json"]
	for _, want := range []string{`"jobvm-repo": "acme/app"`, `"jobvm-version": "0.1.0"`, `"jobvm-cache-job": "556/9001"`, "jobvm-jit-config", "custom-thing", "sha256"} {
		if !strings.Contains(md, want) {
			t.Errorf("metadata.json has no %q:\n%s", want, md)
		}
	}
	if !strings.Contains(files["launch.json"], "no capacity, try next") {
		t.Errorf("launch.json: %s", files["launch.json"])
	}
	if !strings.Contains(files["github-job.json"], `"conclusion": "failure"`) || strings.Contains(files["github-job.json"], "secret_field_not_kept") {
		t.Errorf("github-job.json: %s", files["github-job.json"])
	}
	if !strings.Contains(files["cache.log"], "jobvm-cache[812]") || !strings.Contains(files["cache.log"], "bundle version 0.0.9") {
		t.Errorf("cache.log: %s", files["cache.log"])
	}
	if !strings.Contains(files["summary.txt"], "repo: acme/app") {
		t.Errorf("summary.txt: %s", files["summary.txt"])
	}
}

func TestLogsFullGoneVMNoToken(t *testing.T) {
	f := newFakeAPI()
	f.get[computeAPI+"projects/p1/aggregated/instances"] = map[string]any{}
	d := fullDeps{API: f, GH: &core.GH{}, Now: time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)}
	c := common{project: "p1", region: "us-central1", name: "jobvm", provider: "gcp"}
	tgt, _ := parseTarget("jobvm", "777")
	path := filepath.Join(t.TempDir(), "out.tar.gz")
	sum, err := writeFullLogs(context.Background(), d, c, tgt, time.Hour, path)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(sum, "\n")
	for _, want := range []string{"the VM is gone", "github: the repository is unknown", "doctor: skipped"} {
		if !strings.Contains(all, want) {
			t.Errorf("summary has no %q:\n%s", want, all)
		}
	}
}

// The archive does not say that a VM is gone when its zone does not answer.
// A silent zone of a region that the install does not use has no line.
func TestLogsFullSilentZone(t *testing.T) {
	const gone, there = "jobvm-777: the VM is gone", "so the VM can still be there"
	svc := map[string]any{"name": "jobvm-controller", "template": map[string]any{"containers": []any{map[string]any{"env": []any{
		map[string]any{"name": "JOBVM_OVERFLOW_REGIONS", "value": "us-east1"}}}}}}
	for _, tc := range []struct {
		zone, want string
		svc        any
	}{
		{"us-central1-b", there, svc}, {"us-east1-b", there, svc}, {"asia-east1-a", gone, svc}, {"asia-east1-a", there, nil},
	} {
		f := newFakeAPI()
		f.get[computeAPI+"projects/p1/aggregated/instances"] = map[string]any{"unreachables": []any{"zones/" + tc.zone}}
		if tc.svc != nil {
			f.get["https://run.googleapis.com/v2/projects/p1/locations/us-central1/services/jobvm-controller"] = tc.svc
		}
		d := fullDeps{API: f, GH: &core.GH{}, Now: time.Date(2026, 11, 22, 1, 0, 0, 0, time.UTC)}
		tgt, _ := parseTarget("jobvm", "777")
		sum, err := writeFullLogs(context.Background(), d, common{project: "p1", region: "us-central1", name: "jobvm", provider: "gcp"}, tgt, time.Hour, filepath.Join(t.TempDir(), "out.tar.gz"))
		if err != nil {
			t.Fatal(err)
		}
		all := strings.Join(sum, "\n")
		if no := map[string]string{gone: tc.zone, there: gone}[tc.want]; !strings.Contains(all, tc.want) || strings.Contains(all, no) {
			t.Errorf("%s silent, service %v: want %q and not %q:\n%s", tc.zone, tc.svc != nil, tc.want, no, all)
		}
	}
}

func TestScrub(t *testing.T) {
	for _, in := range []string{
		"token ghp_abcdefghijklmnopqrstuvwxyz0123",
		"runner glrt-t1_abcdefghijklmnopqrstuvwxyz started",
		"GITLAB_TOKEN glpat-abcdefghijklmnopqrst",
		"Authorization: Bearer abcdefghijklmnop",
		"https://user:pw12345@host/x",
		"password=hunter22",
		`{"client_secret": "abcdef123"}`,
		"-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----",
		"https://storage.googleapis.com/b/o?X-Goog-Signature=abcdef&X-Goog-Credential=sa%40p",
	} {
		out := scrub(in)
		if !strings.Contains(out, redacted) {
			t.Errorf("scrub(%q) = %q: nothing redacted", in, out)
		}
		if leak(out) != "" {
			t.Errorf("scrub(%q) = %q: still a leak", in, out)
		}
	}
	for _, keep := range []string{"cache: no token for the download", "launch: done", "jobvm-agent: boot: 4.1s since kernel start"} {
		if scrub(keep) != keep {
			t.Errorf("scrub(%q) = %q: changed a plain line", keep, scrub(keep))
		}
	}
}

func TestArchiveRefusesLeak(t *testing.T) {
	a := &archive{files: []archiveFile{{name: "x", data: []byte("ghp_abcdefghijklmnopqrstuvwxyz0123")}}}
	if err := a.write(io.Discard, time.Now()); err == nil {
		t.Fatal("want a refusal")
	}
}

// A GitLab job VM: the archive keeps the GitLab settings and drops the
// runner token (internal/gitlab/vm.go).
func TestFilterMetadataGitLab(t *testing.T) {
	tok := "glrt-t1_abcdefghijklmnopqrstuvwxyz"
	kept, _, dropped := filterMetadata(map[string]string{
		"jobvm-forge": "gitlab", "jobvm-forge-url": "https://gitlab.example.com", "jobvm-gitlab-tag": "jobvm/cpu=4",
		"jobvm-gitlab-wait-timeout": "120", "jobvm-runner-token": tok,
	})
	if kept["jobvm-forge"] != "gitlab" || kept["jobvm-forge-url"] != "https://gitlab.example.com" || kept["jobvm-gitlab-tag"] != "jobvm/cpu=4" {
		t.Errorf("kept = %v", kept)
	}
	if len(dropped) != 1 || dropped[0] != "jobvm-runner-token" {
		t.Errorf("dropped = %v, want the token key", dropped)
	}
	for k, v := range kept {
		if strings.Contains(v, tok) {
			t.Errorf("the token is in %s", k)
		}
	}
	if leak(tok) == "" {
		t.Error("leak does not see a runner token")
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
