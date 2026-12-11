// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

const gateRepoName = "projects/p1/locations/us-central1/repositories/jobvm-buildcache-gate"

// TestDockerCacheGate: with the gate (design B), the gate repository must
// be writable by the controller and not by the runner (F-01).
func TestDockerCacheGate(t *testing.T) {
	srv := statusServer(t, 200)
	gateEnv := envItem("JOBVM_DOCKER_CACHE_GATE", "us-central1-docker.pkg.dev/p1/jobvm-buildcache-gate")
	gate := func() *fakeAPI {
		f := healthy(srv.URL, gateEnv)
		f.set("GET", artifactAPI+gateRepoName, map[string]any{"format": "DOCKER", "mode": "STANDARD_REPOSITORY",
			"cleanupPolicies": map[string]any{"delete-old": map[string]any{}, "delete-refs": map[string]any{}}})
		f.set("GET", artifactAPI+gateRepoName+":getIamPolicy", map[string]any{"bindings": []any{
			map[string]any{"role": "roles/artifactregistry.writer", "members": []string{"serviceAccount:" + ctlSA}}}})
		return f
	}
	want(t, runCheck(t, checker(t, gate(), srv, nil), "gcp.docker-cache"), provider.Pass, "writable by the controller only, 2 cleanup policies")

	f := gate()
	f.set("GET", artifactAPI+gateRepoName+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/artifactregistry.writer", "members": []string{"serviceAccount:" + ctlSA, "serviceAccount:" + runSA}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache"), provider.Fail, "the runner service account can write to the gate repository")

	f = gate()
	f.set("GET", artifactAPI+gateRepoName+":getIamPolicy", map[string]any{"bindings": []any{}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache"), provider.Fail, "the controller service account cannot write")

	f = gate()
	f.set("GET", artifactAPI+gateRepoName, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache"), provider.Fail, "gate repository")
}

// TestFeaturesDockerCacheAutoGate: with the gate (design B) the automatic
// cache is no risk.
func TestFeaturesDockerCacheAutoGate(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, envItem("JOBVM_DOCKER_CACHE_AUTO", "true"), envItem("JOBVM_DOCKER_CACHE_BACKEND", "gate"),
		envItem("JOBVM_DOCKER_CACHE_GATE", "us-central1-docker.pkg.dev/p1/jobvm-buildcache-gate"))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	want(t, r, provider.Pass, "the gate (docker_layer_cache_gate, design B)")
}
