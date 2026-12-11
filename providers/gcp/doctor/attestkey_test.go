// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

const (
	attestCK      = "projects/p1/locations/us-central1/keyRings/jobvm-attest-ab/cryptoKeys/runtime-attestation"
	attestKV      = attestCK + "/cryptoKeyVersions/1"
	attestBucket  = "jobvm-profiles-p1-ab"
	attestCondExp = `resource.name.startsWith("projects/_/buckets/jobvm-profiles-p1-ab/objects/attestations/")`
	jobsCondExp   = `resource.name.startsWith("projects/_/buckets/jobvm-profiles-p1-ab/objects/jobs/")`
)

// attestHealthy is an install with runtime_attestation and the module key.
func attestHealthy(url string) *fakeAPI {
	f := healthy(url,
		map[string]any{"name": "JOBVM_ATTEST", "value": "true"},
		map[string]any{"name": "JOBVM_ATTEST_KEY", "value": attestKV},
		map[string]any{"name": "JOBVM_EBPF_UPLOAD_URL", "value": "gs://" + attestBucket + "/jobs"})
	f.set("GET", kmsAPI+attestKV, map[string]any{"state": "ENABLED", "algorithm": "EC_SIGN_P256_SHA256"})
	f.set("POST", kmsAPI+attestCK+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": attestSignRole, "members": []string{"serviceAccount:" + ctlSA}}}})
	f.set("GET", storageAPI+"b/"+attestBucket+"/iam", attestBucketPolicy())
	return f
}

func attestBucketPolicy(extra ...map[string]any) map[string]any {
	b := []any{
		map[string]any{"role": "roles/storage.objectCreator", "members": []string{"serviceAccount:" + ctlSA},
			"condition": map[string]any{"title": "jobvm-attestations", "expression": attestCondExp}},
		map[string]any{"role": "roles/storage.objectCreator", "members": []string{"serviceAccount:" + ctlSA},
			"condition": map[string]any{"title": "jobvm-profile-folders", "expression": jobsCondExp}},
		map[string]any{"role": "roles/storage.objectViewer", "members": []string{"serviceAccount:" + ctlSA},
			"condition": map[string]any{"title": "jobvm-profile-files", "expression": jobsCondExp}},
	}
	for _, e := range extra {
		b = append(b, e)
	}
	return map[string]any{"bindings": b}
}

func TestAttestKey(t *testing.T) {
	srv := statusServer(t, 200)
	check := func(f *fakeAPI) provider.Result { return runCheck(t, checker(t, f, srv, nil), "gcp.attest-key") }

	want(t, check(attestHealthy(srv.URL)), provider.Pass, "runtime-attestation (EC_SIGN_P256_SHA256)")

	// Off (the default): a PASS, no warning.
	want(t, check(healthy(srv.URL)), provider.Pass, "runtime attestation is off")

	// Dry run: a warning.
	f := healthy(srv.URL,
		map[string]any{"name": "JOBVM_ATTEST", "value": "true"},
		map[string]any{"name": "JOBVM_ATTEST_KEY", "value": "dry-run"},
		map[string]any{"name": "JOBVM_EBPF_UPLOAD_URL", "value": "gs://" + attestBucket + "/jobs"})
	want(t, check(f), provider.Warn, "dry run")

	// A bad key name.
	f = healthy(srv.URL,
		map[string]any{"name": "JOBVM_ATTEST", "value": "true"},
		map[string]any{"name": "JOBVM_ATTEST_KEY", "value": attestCK},
		map[string]any{"name": "JOBVM_EBPF_UPLOAD_URL", "value": "gs://" + attestBucket + "/jobs"})
	want(t, check(f), provider.Fail, "is not a key version")

	// No key version.
	f = attestHealthy(srv.URL)
	f.set("GET", kmsAPI+attestKV, &HTTPError{Code: 404})
	want(t, check(f), provider.Fail, "not found")

	// RSA PKCS #1 SHA-256: accepted.
	f = attestHealthy(srv.URL)
	f.set("GET", kmsAPI+attestKV, map[string]any{"state": "ENABLED", "algorithm": "RSA_SIGN_PKCS1_3072_SHA256"})
	want(t, check(f), provider.Pass, "RSA_SIGN_PKCS1_3072_SHA256")

	// Another algorithm, a disabled version.
	for _, alg := range []string{"RSA_SIGN_PSS_2048_SHA256", "EC_SIGN_P384_SHA384", "EC_SIGN_ED25519"} {
		f = attestHealthy(srv.URL)
		f.set("GET", kmsAPI+attestKV, map[string]any{"state": "ENABLED", "algorithm": alg})
		want(t, check(f), provider.Fail, "the algorithm is "+alg)
	}
	f = attestHealthy(srv.URL)
	f.set("GET", kmsAPI+attestKV, map[string]any{"state": "DISABLED", "algorithm": "EC_SIGN_P256_SHA256"})
	want(t, check(f), provider.Fail, "the key version is DISABLED")

	// No right to read the key version: a warning.
	f = attestHealthy(srv.URL)
	f.set("GET", kmsAPI+attestKV, &HTTPError{Code: 403})
	want(t, check(f), provider.Warn, "cannot read the key version")

	// The controller has no sign role.
	f = attestHealthy(srv.URL)
	f.set("POST", kmsAPI+attestCK+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/cloudkms.viewer", "members": []string{"serviceAccount:" + ctlSA}}}})
	want(t, check(f), provider.Fail, "has no roles/cloudkms.signerVerifier")

	// The runner service account has a role on the key (also a
	// conditional one).
	f = attestHealthy(srv.URL)
	f.set("POST", kmsAPI+attestCK+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": attestSignRole, "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": "roles/cloudkms.signer", "members": []string{"serviceAccount:" + runSA},
			"condition": map[string]any{"title": "x", "expression": "true"}}}})
	want(t, check(f), provider.Fail, runSA+" has roles/cloudkms.signer on the key")

	// The controller can overwrite in attestations/.
	f = attestHealthy(srv.URL)
	f.set("GET", storageAPI+"b/"+attestBucket+"/iam", attestBucketPolicy(
		map[string]any{"role": "roles/storage.objectAdmin", "members": []string{"serviceAccount:" + ctlSA}}))
	want(t, check(f), provider.Fail, "roles/storage.objectAdmin on attestations/")

	// A write role only on jobs/: no problem for attestations/.
	f = attestHealthy(srv.URL)
	f.set("GET", storageAPI+"b/"+attestBucket+"/iam", attestBucketPolicy(
		map[string]any{"role": "roles/storage.objectUser", "members": []string{"serviceAccount:" + ctlSA},
			"condition": map[string]any{"title": "j", "expression": jobsCondExp}}))
	want(t, check(f), provider.Pass, "create-only")

	// No create role on attestations/.
	f = attestHealthy(srv.URL)
	f.set("GET", storageAPI+"b/"+attestBucket+"/iam", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/storage.objectCreator", "members": []string{"serviceAccount:" + ctlSA},
			"condition": map[string]any{"title": "jobvm-profile-folders", "expression": jobsCondExp}}}})
	want(t, check(f), provider.Fail, "no roles/storage.objectCreator on attestations/")

	// The legacy upload: the runner can create in attestations/.
	f = attestHealthy(srv.URL)
	f.set("GET", storageAPI+"b/"+attestBucket+"/iam", attestBucketPolicy(
		map[string]any{"role": "roles/storage.objectCreator", "members": []string{"serviceAccount:" + runSA}}))
	want(t, check(f), provider.Warn, "ebpf_profiles_legacy_upload")

	// No profiles bucket.
	f = healthy(srv.URL,
		map[string]any{"name": "JOBVM_ATTEST", "value": "true"},
		map[string]any{"name": "JOBVM_ATTEST_KEY", "value": attestKV})
	for k, v := range attestHealthy(srv.URL).resp {
		if _, ok := f.resp[k]; !ok {
			f.resp[k] = v
		}
	}
	want(t, check(f), provider.Fail, "names no bucket")
}
