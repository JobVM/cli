// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/scrub"
	"github.com/jobvm/cli/provider"
)

const exportSecret = "projects/p1/secrets/pyro-headers"

func exportEnv(endpoint string, secret bool) []map[string]any {
	e := []map[string]any{envItem("JOBVM_EBPF_PROFILE_EXPORT", "pyroscope"), envItem("JOBVM_EBPF_PROFILE_ENDPOINT", endpoint)}
	if secret {
		e = append(e, envItem("JOBVM_EBPF_PROFILE_SECRET", exportSecret+"/versions/latest"))
	}
	return e
}

func TestProfileExport(t *testing.T) {
	srv := statusServer(t, 200)
	run := func(f *fakeAPI) provider.Result {
		return runCheck(t, checker(t, f, srv, nil), "gcp.profile-export")
	}

	// Only an install with the export has the check.
	for _, ch := range checker(t, healthy(srv.URL), srv, nil).Checks() {
		if ch.ID == "gcp.profile-export" {
			t.Fatal("gcp.profile-export without ebpf_profile_export")
		}
	}

	r := run(healthy(srv.URL, exportEnv("https://profiles.example.com/pyro", false)...))
	want(t, r, provider.Pass, "https://profiles.example.com (pyroscope)")
	want(t, r, provider.Pass, "leave the project")
	want(t, r, provider.Pass, "no auth_secret")

	want(t, run(healthy(srv.URL, exportEnv("http://profiles.example.com", false)...)), provider.Warn, "without TLS")

	// The secret with an enabled version and the read right of the runner.
	f := healthy(srv.URL, exportEnv("https://profiles.example.com", true)...)
	f.set("GET", secretsAPI+exportSecret+"/versions", map[string]any{"versions": []any{map[string]any{"name": exportSecret + "/versions/1"}}})
	f.set("POST", secretsAPI+exportSecret+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/secretmanager.secretAccessor", "members": []string{"serviceAccount:" + runSA}}}})
	r = run(f)
	want(t, r, provider.Pass, "auth_secret pyro-headers: 1 enabled versions")
	for _, c := range f.calls {
		if strings.Contains(c, ":access") {
			t.Errorf("the check read a secret value: %s", c)
		}
	}

	// No read right for the runner.
	f.set("POST", secretsAPI+exportSecret+":getIamPolicy", map[string]any{})
	want(t, run(f), provider.Fail, "runner service account cannot read the secret pyro-headers")

	// No enabled version.
	f.set("GET", secretsAPI+exportSecret+"/versions", map[string]any{})
	want(t, run(f), provider.Fail, "no enabled version")

	// No secret.
	f.set("GET", secretsAPI+exportSecret+"/versions", &HTTPError{Code: 404})
	r = run(f)
	want(t, r, provider.Fail, "does not exist")
	if !strings.Contains(r.Fix, "gcloud secrets create --data-file=- pyro-headers") {
		t.Errorf("fix %q", r.Fix)
	}
	// The scrub of the output removes the text after a word such as "token".
	if fix := strings.ReplaceAll(r.Fix, "pyro-headers", "pyro-token"); scrub.Text(fix) != fix {
		t.Errorf("the scrub changes the command: %q", scrub.Text(fix))
	}
}

func TestProfileExportShowsNoPath(t *testing.T) {
	srv := statusServer(t, 200)
	c := checker(t, healthy(srv.URL, exportEnv("https://profiles.example.com/tenant-42/push", false)...), srv, nil)
	for _, ch := range c.Checks() {
		if ch.ID != "gcp.profile-export" {
			continue
		}
		r := ch.Run(context.Background())
		all := r.Reason + strings.Join(r.Details, " ") + r.Fix
		if strings.Contains(all, "tenant-42") {
			t.Errorf("the result shows the endpoint path: %s", all)
		}
	}
}
