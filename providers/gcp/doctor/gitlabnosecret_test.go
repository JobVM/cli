// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// With --no-secret-access, the image check does not read the GitLab token.
func TestGitLabImageNoSecretAccess(t *testing.T) {
	for _, no := range []string{"", "true"} {
		srv := statusServer(t, 200)
		f := healthy(srv.URL, map[string]any{"name": "JOBVM_GITLAB", "value": `{"url":"https://gitlab.example","projects":["a/b"],"launch":true}`})
		for _, i := range []struct{ fam, arch, lab string }{{"x", "X86_64", "yes"}, {"a", "ARM64", "no"}} {
			f.set("GET", computeAPI+"projects/p1/global/images/family/"+i.fam, map[string]any{"name": i.fam + "-1", "status": "READY",
				"architecture": i.arch, "creationTimestamp": ts(time.Hour), "labels": map[string]string{"gitlab-runner": i.lab}})
		}
		f.set("GET", secretsAPI+"projects/p1/secrets/gl-tok/versions/latest:access", &HTTPError{Code: 403, Msg: "denied"})
		c := checker(t, f, srv, nil)
		c.F.Secrets["JOBVM_GITLAB_TOKEN"] = SecretRef{Secret: "gl-tok", Version: "latest"}
		c.F.Params["no-secret-access"] = no
		want(t, runCheck(t, c, "gcp.gitlab-image"), provider.Warn, "cannot read the GitLab runner tags")
		read := slices.ContainsFunc(f.calls, func(s string) bool { return strings.Contains(s, "gl-tok") && strings.Contains(s, ":access") })
		if read != (no == "") {
			t.Errorf("no-secret-access %q: the check read the token: %v", no, read)
		}
	}
}
