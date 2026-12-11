// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

const cmekKey = "projects/kms-p/locations/us-central1/keyRings/jobvm/cryptoKeys/disks"

// cmekHealthy is an install with kms_key that is set up well.
func cmekHealthy(url string) *fakeAPI {
	f := healthy(url,
		map[string]any{"name": "JOBVM_KMS_KEY", "value": cmekKey},
		map[string]any{"name": "JOBVM_STATE_BUCKET", "value": "ab"})
	f.set("GET", kmsAPI+cmekKey, map[string]any{"purpose": "ENCRYPT_DECRYPT", "primary": map[string]any{"state": "ENABLED"}})
	f.set("GET", crmAPI+"projects/p1", map[string]any{"projectNumber": "123"})
	f.set("POST", kmsAPI+cmekKey+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": kmsRole, "members": []string{
			"serviceAccount:service-123@compute-system.iam.gserviceaccount.com",
			"serviceAccount:service-123@gs-project-accounts.iam.gserviceaccount.com",
			"serviceAccount:service-123@gcp-sa-artifactregistry.iam.gserviceaccount.com",
		}}}})
	enc := map[string]any{"encryption": map[string]any{"defaultKmsKeyName": cmekKey}}
	f.set("GET", storageAPI+"b/cb", enc)
	f.set("GET", storageAPI+"b/ab", enc)
	f.set("GET", artifactAPI+mirrorRepoName, map[string]any{"kmsKeyName": cmekKey})
	f.set("GET", artifactAPI+buildcacheRepoName, map[string]any{"kmsKeyName": cmekKey})
	return f
}

func TestCMEK(t *testing.T) {
	srv := statusServer(t, 200)
	want(t, runCheck(t, checker(t, cmekHealthy(srv.URL), srv, nil), "gcp.cmek"), provider.Pass, "2 buckets and 2 repositories")

	// No kms_key: no check.
	for _, ch := range checker(t, healthy(srv.URL), srv, nil).Checks() {
		if ch.ID == "gcp.cmek" {
			t.Fatal("gcp.cmek without JOBVM_KMS_KEY")
		}
	}

	f := cmekHealthy(srv.URL)
	f.set("POST", kmsAPI+cmekKey+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": kmsRole, "members": []string{"serviceAccount:service-123@gs-project-accounts.iam.gserviceaccount.com"}}}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.cmek")
	want(t, r, provider.Fail, "Compute Engine service agent")
	want(t, r, provider.Fail, "Artifact Registry service agent")

	f = cmekHealthy(srv.URL)
	f.set("GET", kmsAPI+cmekKey, map[string]any{"purpose": "ENCRYPT_DECRYPT", "primary": map[string]any{"state": "DISABLED"}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cmek"), provider.Fail, "DISABLED")

	f = cmekHealthy(srv.URL)
	f.set("GET", storageAPI+"b/cb", map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cmek"), provider.Fail, "bucket cb has no default key")

	f = cmekHealthy(srv.URL)
	f.set("GET", artifactAPI+buildcacheRepoName, map[string]any{})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cmek"), provider.Fail, "repository jobvm-buildcache has no CMEK")

	f = cmekHealthy(srv.URL)
	f.set("GET", kmsAPI+cmekKey, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cmek"), provider.Fail, "not found")

	// No right to read the key: a warning, not a failure.
	f = cmekHealthy(srv.URL)
	f.set("GET", kmsAPI+cmekKey, &HTTPError{Code: 403})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.cmek"), provider.Warn, "cannot read the key")

	// A key in another region.
	f = cmekHealthy(srv.URL)
	other := "projects/kms-p/locations/europe-west4/keyRings/jobvm/cryptoKeys/disks"
	f2 := healthy(srv.URL, map[string]any{"name": "JOBVM_KMS_KEY", "value": other})
	for k, v := range f.resp {
		if _, ok := f2.resp[k]; !ok {
			f2.resp[k] = v
		}
	}
	f2.set("GET", kmsAPI+other, map[string]any{"purpose": "ENCRYPT_DECRYPT", "primary": map[string]any{"state": "ENABLED"}})
	f2.set("POST", kmsAPI+other+":getIamPolicy", f.resp["POST "+kmsAPI+cmekKey+":getIamPolicy"])
	want(t, runCheck(t, checker(t, f2, srv, nil), "gcp.cmek"), provider.Fail, "not in the region us-central1")
}
