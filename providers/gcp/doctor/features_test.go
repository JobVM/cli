// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// envItem is one plain env value of the fake service.
func envItem(k, v string) map[string]any { return map[string]any{"name": k, "value": v} }

// featureNames are the switches that gcp.features shows, in print order.
var featureNames = []string{
	"enable_ssh_label", "debug_public_repos", "debug_max_minutes", "spot_history",
	"insights_run_paths", "docker_layer_cache_auto", "setup_page", "runson_labels",
	"ebpf_profiles_legacy_upload", "unsafe_io", "obi_default", "build_records", "regional_insert",
	"prestart", "slow_start_failover", "agent_delivery",
}

func TestFeaturesDefaults(t *testing.T) {
	srv := statusServer(t, 200)
	// The healthy fake sets none of the switches: each line shows the
	// default of the controller.
	r := runCheck(t, checker(t, healthy(srv.URL), srv, nil), "gcp.features")
	want(t, r, provider.Pass, "")
	if r.Fix != "" {
		t.Errorf("fix %q, want none", r.Fix)
	}
	if len(r.Details) != len(featureNames) {
		t.Fatalf("got %d details, want %d: %q", len(r.Details), len(featureNames), r.Details)
	}
	for i, n := range featureNames {
		if !strings.HasPrefix(r.Details[i], n+" = ") {
			t.Errorf("detail %d = %q, want the prefix %q", i, r.Details[i], n+" = ")
		}
	}
	for _, w := range []string{
		"enable_ssh_label = false",
		"debug= does nothing",
		"debug_public_repos = false",
		"debug_max_minutes = 60",
		"spot_history = true",
		"insights_run_paths = true",
		"App event workflow_run",
		"Contents: read",
		"docker_layer_cache_auto = false",
		"setup_page = auto",
		"runson_labels = false",
		"ebpf_profiles_legacy_upload = false",
		"unsafe_io = false",
		"obi_default = false",
		"build_records = none",
		"regional_insert = false",
		"prestart = off",
		"slow_start_failover = 0s",
		"agent_delivery = gzip",
	} {
		want(t, r, provider.Pass, w)
	}
}

func TestFeaturesSet(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL,
		envItem("JOBVM_SSH_LABEL", "true"),
		envItem("JOBVM_DEBUG_PUBLIC_REPOS", "true"),
		envItem("JOBVM_DEBUG_MAX_MINUTES", "30"),
		envItem("JOBVM_SPOT_HISTORY", "false"),
		envItem("JOBVM_RUN_PATHS", "false"),
		envItem("JOBVM_DOCKER_CACHE_AUTO", "false"),
		envItem("JOBVM_SETUP_PAGE", "off"),
		envItem("JOBVM_RUNSON_LABELS", "true"),
		envItem("JOBVM_EBPF_UPLOAD_URL", "gs://jobvm-profiles/jobs"),
		envItem("JOBVM_EBPF_LEGACY_UPLOAD", "false"),
		envItem("JOBVM_UNSAFE_IO", "true"),
		envItem("JOBVM_BUILD_RECORDS", "gradle,go"),
		envItem("JOBVM_REGIONAL_INSERT", "true"),
		envItem("JOBVM_PRESTART", "on"),
		envItem("JOBVM_SLOW_START_FAILOVER", "75s"),
	)
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	for _, w := range []string{
		"enable_ssh_label = true",
		"debug_public_repos = true",
		"debug_max_minutes = 30",
		"spot_history = false",
		"insights_run_paths = false",
		"docker_layer_cache_auto = false",
		"setup_page = off",
		"runson_labels = true",
		"ebpf_profiles_legacy_upload = false",
		"unsafe_io = true",
		"build_records = gradle,go",
		"regional_insert = true",
		"prestart = on",
		"slow_start_failover = 75s",
	} {
		want(t, r, provider.Pass, w)
	}
	if strings.Contains(strings.Join(r.Details, "|"), "debug= does nothing") {
		t.Errorf("enable_ssh_label = true, but a detail says debug= does nothing: %q", r.Details)
	}
}

// TestFeaturesOBISmall: obi_default = true with the default job shape
// (2 vCPU, below labels.OBIMinCPU) gives a WARN with the measured cost.
// It is not a block: the line says what the switch does.
func TestFeaturesOBISmall(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, envItem("JOBVM_OBI_DEFAULT", "true"))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	want(t, r, provider.Warn, "obi_default on the default job shape (2 vCPU)")
	want(t, r, provider.Warn, "obi_default = true: OpenTelemetry eBPF Instrumentation on each Linux job")
	for _, w := range []string{"23 %", "obi_default = false", "extras=obi with cpu=4 or more"} {
		if !strings.Contains(r.Fix, w) {
			t.Errorf("fix %q, want %q", r.Fix, w)
		}
	}
	// obi_default = false: no risk.
	f = healthy(srv.URL, envItem("JOBVM_OBI_DEFAULT", "false"))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.features"), provider.Pass, "obi_default = false")
}

func TestFeaturesDockerCacheAuto(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, envItem("JOBVM_DOCKER_CACHE_AUTO", "true"), envItem("JOBVM_DOCKER_CACHE_BACKEND", "registry"))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	want(t, r, provider.Warn, "docker_layer_cache_auto")
	want(t, r, provider.Warn, "RISK: ")
	want(t, r, provider.Warn, "docker_layer_cache_auto = true")
	if !strings.Contains(r.Fix, "docker_layer_cache_auto = false") {
		t.Errorf("fix %q, want docker_layer_cache_auto = false", r.Fix)
	}
}

func TestFeaturesDockerCacheAutoNoRepo(t *testing.T) {
	// Terraform sets JOBVM_DOCKER_CACHE_AUTO only with a cache repository.
	// Without the repository, the controller adds no cache: no risk.
	srv := statusServer(t, 200)
	f := healthy(srv.URL, envItem("JOBVM_DOCKER_CACHE_AUTO", "true"), envItem("JOBVM_DOCKER_CACHE_BACKEND", "registry"))
	c := checker(t, f, srv, nil)
	delete(c.F.Env, "JOBVM_DOCKER_CACHE")
	r := runCheck(t, c, "gcp.features")
	want(t, r, provider.Pass, "docker_layer_cache_auto = false")
}

// TestFeaturesDockerCacheGHA: the backend gha with the keyless cache (the
// default of Terraform) has no F-01 risk. In the direct mode it has.
func TestFeaturesDockerCacheGHA(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, envItem("JOBVM_DOCKER_CACHE_AUTO", "true"), envItem("JOBVM_DOCKER_CACHE_BACKEND", "gha"),
		envItem("JOBVM_CACHE_KEYLESS", "true"))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	want(t, r, provider.Pass, "docker_layer_cache_auto = true")
	want(t, r, provider.Pass, "backend gha")
	if strings.Contains(r.Reason+strings.Join(r.Details, "|"), "RISK") {
		t.Errorf("gha with the keyless cache shows a risk: %q %q", r.Reason, r.Details)
	}
	// The controller default (no JOBVM_DOCKER_CACHE_AUTO) is on with gha
	// and the keyless cache.
	f = healthy(srv.URL, envItem("JOBVM_CACHE_KEYLESS", "true"))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.features"), provider.Pass, "docker_layer_cache_auto = true")

	f = healthy(srv.URL, envItem("JOBVM_DOCKER_CACHE_AUTO", "true"), envItem("JOBVM_CACHE_KEYLESS", "false"))
	r = runCheck(t, checker(t, f, srv, nil), "gcp.features")
	want(t, r, provider.Warn, "direct mode")
	want(t, r, provider.Warn, "RISK: ")
}

func TestFeaturesLegacyUpload(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL,
		envItem("JOBVM_EBPF_UPLOAD_URL", "gs://jobvm-profiles/jobs"),
		envItem("JOBVM_EBPF_LEGACY_UPLOAD", "true"))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	want(t, r, provider.Warn, "ebpf_profiles_legacy_upload")
	want(t, r, provider.Warn, "RISK: a job can create")
	if !strings.Contains(r.Fix, "ebpf_profiles_legacy_upload = false") {
		t.Errorf("fix %q, want ebpf_profiles_legacy_upload = false", r.Fix)
	}
}

func TestFeaturesBothRisks(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL,
		envItem("JOBVM_DOCKER_CACHE_AUTO", "true"),
		envItem("JOBVM_EBPF_UPLOAD_URL", "gs://jobvm-profiles/jobs"),
		envItem("JOBVM_EBPF_LEGACY_UPLOAD", "true"))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	want(t, r, provider.Warn, "2 risk switches")
	for _, w := range []string{"docker_layer_cache_auto = false", "ebpf_profiles_legacy_upload = false"} {
		if !strings.Contains(r.Fix, w) {
			t.Errorf("fix %q, want %q", r.Fix, w)
		}
	}
}

func TestFeaturesBadValue(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, envItem("JOBVM_UNSAFE_IO", "yes"), envItem("JOBVM_PRESTART", "maybe"))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	want(t, r, provider.Pass, `unsafe_io = "yes"`)
	want(t, r, provider.Pass, "not valid")
	want(t, r, provider.Pass, `prestart = "maybe"`)
}

func TestFeaturesNoService(t *testing.T) {
	srv := statusServer(t, 200)
	f := newFake()
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	want(t, r, provider.Skip, "controller env unknown")
}

func TestFeaturesNoSecret(t *testing.T) {
	// The check reads only the switch names. A secret env value never
	// gets into the result.
	srv := statusServer(t, 200)
	f := healthy(srv.URL, envItem("GITHUB_TOKEN_PLAIN", "ghp_secretvalue"),
		envItem("JOBVM_SETUP_TOKEN", "setup-secret-value"))
	r := runCheck(t, checker(t, f, srv, nil), "gcp.features")
	all := r.Reason + r.Fix + strings.Join(r.Details, "")
	for _, s := range []string{"ghp_secretvalue", "setup-secret-value"} {
		if strings.Contains(all, s) {
			t.Errorf("the result has the secret %q: %q", s, all)
		}
	}
}
