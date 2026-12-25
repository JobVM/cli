// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestDeniedReadGuidance(t *testing.T) {
	bucket := &HTTPError{Code: 403, Msg: "c@p1.iam.gserviceaccount.com does not have storage.buckets.get access to the bucket. Permission 'storage.buckets.get' denied on resource"}
	object := &HTTPError{Code: 403, Msg: "c@p1.iam.gserviceaccount.com does not have storage.objects.get access. Permission 'storage.objects.get' denied on resource"}
	off := &HTTPError{Code: 403, Msg: "Cloud Tasks API has not been used in project 1 before or it is disabled. Enable it by visiting https://console.developers.google.com/apis/api/cloudtasks.googleapis.com/overview?project=1"}
	rate := &HTTPError{Code: 403, Msg: "Rate Limit Exceeded"}
	srv := statusServer(t, 200)
	run := func(self bool, id string, host string, answer error) provider.Result {
		f := healthy(srv.URL, envKV("JOBVM_STATE_BUCKET", "ab"))
		c := checker(t, f, srv, nil)
		c.Self = self
		c.API = failAPI{fakeAPI: f, part: host, err: answer}
		return runCheck(t, c, id)
	}
	for _, x := range []struct {
		name   string
		self   bool
		id     string
		host   string
		err    error
		status provider.Status
		reason string
		fix    string
	}{
		{"normal limit", true, "gcp.cache", "storage", bucket, provider.Skip, "not checked: no permission to read the cache bucket (missing permission storage.buckets.get)",
			"This is normal: the account of the controller does not have this permission, and it does not need it. Run the check with your own account: jobvm doctor --only gcp.cache"},
		{"CLI", false, "gcp.cache", "storage", bucket, provider.Skip, "(missing permission storage.buckets.get)",
			"give your account a role with the permission storage.buckets.get on project p1, then run jobvm doctor --only gcp.cache"},
		{"own state", true, "gcp.pool-advisor", "storage", object, provider.Warn, "the controller may not read its own state: the pool advice state (missing permission storage.objects.get)", "terraform apply"},
		{"own state", true, "gcp.quota-headroom", "storage", object, provider.Warn, "the controller may not read its own state", "terraform apply"},
		{"own state", true, "gcp.provisioning", "storage", object, provider.Warn, "the controller may not read its own state", "terraform apply"},
		{"state, CLI", false, "gcp.pool-advisor", "storage", object, provider.Skip, "not checked", "give your account a role with the permission storage.objects.get"},
		{"state, CLI", false, "gcp.quota-headroom", "storage", object, provider.Skip, "not checked", "storage.objects.get"},
		{"state, CLI", false, "gcp.license", "storage", object, provider.Skip, "not checked", "storage.objects.get"},
		{"API off", true, "gcp.tasks", "cloudtasks", off, provider.Skip, "an API is off in the project", "gcloud services enable cloudtasks.googleapis.com --project p1"},
		{"rate limit", true, "gcp.pool-advisor", "storage", rate, provider.Skip, "rate limit", "wait 1 minute"},
		{"no answer", true, "gcp.pool-advisor", "storage", &HTTPError{Code: 503, Msg: "try again"}, provider.Warn, "HTTP 503", "wait some minutes"},
	} {
		r := run(x.self, x.id, x.host, x.err)
		if r.Status != x.status || !strings.Contains(r.Reason, x.reason) || !strings.Contains(r.Fix, x.fix) {
			t.Errorf("%s %s: %s %q, fix %q", x.name, x.id, r.Status, r.Reason, r.Fix)
		}
		if IsDenied(x.err) {
			if strings.Contains(r.Reason, "HTTP 403") || !strings.Contains(strings.Join(r.Details, "\n"), "answer of Google: "+x.err.Error()) {
				t.Errorf("%s %s: the answer of Google is not in the details only: %q %v", x.name, x.id, r.Reason, r.Details)
			}
		}
	}
}

// failAPI answers err to each call of an API.
type failAPI struct {
	*fakeAPI
	part string
	err  error
}

func (f failAPI) Get(ctx context.Context, u string, out any) error {
	if strings.HasPrefix(u, "https://"+f.part+".") {
		return f.err
	}
	return f.fakeAPI.Get(ctx, u, out)
}
