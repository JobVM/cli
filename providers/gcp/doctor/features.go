// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/provider"
)

// --- Feature switches (docs/doctor-checks.md, "Feature switches") ------------------

// gceMetadataValueMax is the GCE limit of one metadata value (256 KiB,
// from the Google docs; internal/agent.GCEMetadataValueMax). The CLI does
// not import internal/agent.
const gceMetadataValueMax = 256 << 10

// The fixes of the two risk switches (the security review of 2026-11-27).
var (
	fixDockerCacheAuto = docsurl.Links("set docker_layer_cache_backend = \"gha\" with cache_keyless = true (the defaults), or docker_layer_cache_auto = false, and terraform apply, unless each person who can run a job may change each image (docs/docker-cache.md, Isolation)")
	// fixOBISmall: the default job shape (%d vCPU) is below
	// labels.OBIMinCPU (%d).
	fixOBISmall     = "the default job shape has %d vCPU: there OBI cut the requests per second of a test service by about 23 %% (e2-standard-2; 2 %% on an n2-standard-4). Set obi_default = false and use the label extras=obi with cpu=%d or more"
	fixAgentDirect  = docsurl.Links("set agent_delivery = \"gzip\" (the default) and terraform apply: the controller ignores direct while startup.sh is larger than 256 KiB (docs/doctor-checks.md#feature-switches-gcpfeatures)")
	fixLegacyUpload = docsurl.Links("rebuild the runner images with the eBPF plugin of 2026-11-27 or newer, then set ebpf_profiles_legacy_upload = false and terraform apply (docs/ebpf.md)")
)

// features is gcp.features: the state of each feature switch of the
// install, from the plain env of the controller service. It is
// information: PASS, or WARN when a risk switch is on. It shows only the
// values of the switches below, never an other env value.
func (c *Checker) features(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	var details, risks, fixes []string
	add := func(name, value, meaning string) {
		details = append(details, name+" = "+value+": "+meaning)
	}

	// The debug= pause (docs/debug.md).
	ssh, sshOK := c.boolEnv("JOBVM_SSH_LABEL", false)
	if ssh {
		add("enable_ssh_label", "true", "SSH through IAP to jobs with ssh=true; debug= holds a failed job")
	} else {
		add("enable_ssh_label", c.shown("JOBVM_SSH_LABEL", "false", sshOK), "no SSH rule; the label debug= does nothing")
	}
	pub, pubOK := c.boolEnv("JOBVM_DEBUG_PUBLIC_REPOS", false)
	if pub {
		add("debug_public_repos", "true", "debug= also holds a job of a public repository (its log shows the VM name and zone)")
	} else {
		add("debug_public_repos", c.shown("JOBVM_DEBUG_PUBLIC_REPOS", "false", pubOK), "debug= is refused for a public repository")
	}
	mins := c.F.Get("JOBVM_DEBUG_MAX_MINUTES", "60")
	if n, err := strconv.Atoi(mins); err == nil && n >= 1 && n <= 60 {
		add("debug_max_minutes", mins, "the longest debug= hold, in minutes")
	} else {
		add("debug_max_minutes", strconv.Quote(mins), "not valid (want 1 to 60)")
	}

	// Spot history (docs/capacity-advice.md).
	if on, ok := c.boolEnv("JOBVM_SPOT_HISTORY", true); on {
		add("spot_history", "true", "a daily read of the Google spot history (events spot.history)")
	} else {
		add("spot_history", c.shown("JOBVM_SPOT_HISTORY", "false", ok), "no spot history read")
	}

	// Run paths. The App permissions are a check of the github stage.
	if on, ok := c.boolEnv("JOBVM_RUN_PATHS", true); on {
		add("insights_run_paths", "true", "one GitHub compare call for each run (events run.paths); needs the App event workflow_run (gh.workflow-run-event checks it) and the App permission Contents: read (gh.auth checks it)")
	} else {
		add("insights_run_paths", c.shown("JOBVM_RUN_PATHS", "false", ok), "no compare call, no run.paths")
	}

	// The automatic Docker layer cache (F-01). The backend gha with the
	// keyless cache has no F-01 risk: the ref scopes and the token binding
	// apply (docs/docker-cache.md).
	switch backend, auto := c.dockerCacheBackend(); {
	case !auto:
		add("docker_layer_cache_auto", "false", "a job uses the Docker layer cache only when it asks for it (backend "+backend+")")
	case backend == "gha" && c.F.Get("JOBVM_CACHE_KEYLESS", "") == "true":
		add("docker_layer_cache_auto", "true", "backend gha: a cache for each docker buildx build on the JobVM cache server; a pull request job writes its own ref scope (token binding)")
	case backend == "gha":
		add("docker_layer_cache_auto", "true", "backend gha in the direct mode (cache_keyless = false): RISK: job code can use the bucket credential of the VM")
		risks = append(risks, "docker_layer_cache_auto")
		fixes = append(fixes, fixDockerCacheAuto)
	case backend == "gate":
		add("docker_layer_cache_auto", "true", "backend gate: a cache for each docker buildx build; the gate (docker_layer_cache_gate, design B) gives a pull request job its own write scope")
	default:
		add("docker_layer_cache_auto", "true", "backend registry: a cache for each docker buildx build; RISK: a pull request job can change the cache of the default branch")
		risks = append(risks, "docker_layer_cache_auto")
		fixes = append(fixes, fixDockerCacheAuto)
	}

	// The GitHub App setup page (docs/github-apps.md).
	switch p := c.F.Get("JOBVM_SETUP_PAGE", "auto"); p {
	case "auto":
		add("setup_page", p, "the setup page is on until the first App exists")
	case "on":
		add("setup_page", p, "the setup page stays on after the first App")
	case "off":
		add("setup_page", p, "the setup page is off")
	default:
		add("setup_page", strconv.Quote(p), "not valid (want auto, on or off)")
	}

	// RunsOn labels (docs/runson-compat.md).
	if on, ok := c.boolEnv("JOBVM_RUNSON_LABELS", false); on {
		add("runson_labels", "true", "jobs with RunsOn labels are JobVM jobs")
	} else {
		add("runson_labels", c.shown("JOBVM_RUNSON_LABELS", "false", ok), "jobs with RunsOn labels are not taken")
	}

	// The old upload of the eBPF profiles (F-06).
	switch legacy, ok := c.boolEnv("JOBVM_EBPF_LEGACY_UPLOAD", false); {
	case !strings.HasPrefix(c.F.Get("JOBVM_EBPF_UPLOAD_URL", ""), "gs://"):
		add("ebpf_profiles_legacy_upload", "false", "no eBPF profile upload")
	case legacy:
		add("ebpf_profiles_legacy_upload", "true", "the runner can write each file of the profiles bucket; RISK: a job can create the per-job files of another VM")
		risks = append(risks, "ebpf_profiles_legacy_upload")
		fixes = append(fixes, fixLegacyUpload)
	default:
		add("ebpf_profiles_legacy_upload", c.shown("JOBVM_EBPF_LEGACY_UPLOAD", "false", ok), "each VM uploads with its own signed policy")
	}

	// Opt-ins without a permission (docs/ebpf.md, docs/start-time.md).
	if on, ok := c.boolEnv("JOBVM_UNSAFE_IO", false); on {
		add("unsafe_io", "true", "unsafe I/O for package installs on each Linux job")
	} else {
		add("unsafe_io", c.shown("JOBVM_UNSAFE_IO", "false", ok), "only jobs with extras=unsafe-io")
	}
	if on, ok := c.boolEnv("JOBVM_OBI_DEFAULT", false); on {
		add("obi_default", "true", "OpenTelemetry eBPF Instrumentation on each Linux job")
		// The default job shape (a bare jobvm label) has fewer vCPU than
		// labels.OBIMinCPU: OBI costs a large part of the CPU there.
		if n := labels.Defaults().CPU; n < labels.OBIMinCPU {
			risks = append(risks, fmt.Sprintf("obi_default on the default job shape (%d vCPU)", n))
			fixes = append(fixes, docsurl.Links(fmt.Sprintf(fixOBISmall, n, labels.OBIMinCPU)))
		}
	} else {
		add("obi_default", c.shown("JOBVM_OBI_DEFAULT", "false", ok), "only jobs with extras=obi")
	}
	if br := c.F.Get("JOBVM_BUILD_RECORDS", "none"); br == "none" {
		add("build_records", br, "the agent changes no build tool setting")
	} else {
		add("build_records", br, "build records of these tools on each job")
	}
	if on, ok := c.boolEnv("JOBVM_REGIONAL_INSERT", false); on {
		add("regional_insert", "true", "one regional insert; Google picks the zone")
	} else {
		add("regional_insert", c.shown("JOBVM_REGIONAL_INSERT", "false", ok), "zonal inserts")
	}
	switch p := c.F.Get("JOBVM_PRESTART", "off"); p {
	case "on":
		add("prestart", p, "early VMs for the later jobs of a run (an idle pre-start VM costs money)")
	case "off":
		add("prestart", p, "no pre-start")
	default:
		add("prestart", strconv.Quote(p), "not valid (want on or off)")
	}
	switch s := c.F.Get("JOBVM_SLOW_START_FAILOVER", "0s"); {
	case !validDuration(s):
		add("slow_start_failover", strconv.Quote(s), "not valid (want a duration such as 75s)")
	case mustDuration(s) == 0:
		add("slow_start_failover", s, "off")
	default:
		add("slow_start_failover", s, "a slow start gets a replacement VM in another region after this time")
	}

	// The agent delivery (the design notes). GET /version of the controller has the mode that the
	// VMs get and the sizes.
	ad := c.readVersions(ctx).AgentDelivery
	sizes := ""
	if ad != nil {
		sizes = fmt.Sprintf(" (startup.sh %d bytes, startup-script %d bytes", ad.AgentBytes, ad.StartupScriptBytes)
		if ad.AgentGzBytes > 0 {
			sizes += fmt.Sprintf(", jobvm-agent-gz %d bytes", ad.AgentGzBytes)
		}
		sizes += ")"
	}
	switch d := c.F.Get("JOBVM_AGENT_DELIVERY", "gzip"); {
	case d == "direct" && ad != nil && (ad.Forced || ad.AgentBytes > gceMetadataValueMax):
		add("agent_delivery", d, fmt.Sprintf("startup.sh is %d bytes, more than the GCE limit of %d bytes for one metadata value: the controller uses gzip%s",
			ad.AgentBytes, gceMetadataValueMax, sizes))
		risks = append(risks, "agent_delivery = direct with startup.sh over 256 KiB")
		fixes = append(fixes, fixAgentDirect)
	case d == "direct":
		add("agent_delivery", d, "startup-script has startup.sh"+sizes)
	case d == "gzip":
		add("agent_delivery", d, "startup-script has the loader, jobvm-agent-gz has startup.sh as base64 of gzip"+sizes)
	default:
		add("agent_delivery", strconv.Quote(d), "not valid (want gzip or direct): the controller uses gzip"+sizes)
	}

	if len(risks) == 0 {
		r := pass("%d feature switches; no risk switch is on", len(details))
		r.Details = details
		return r
	}
	noun := "switch"
	if len(risks) > 1 {
		noun = "switches"
	}
	r := warn(strings.Join(fixes, "; "), "%d risk %s on: %s", len(risks), noun, strings.Join(risks, ", "))
	r.Steps = fixes
	for _, x := range risks {
		r.Items = append(r.Items, provider.Item{Name: x, Severity: provider.Medium})
	}
	r.Details = details
	return r
}

// boolEnv reads a true or false env value. Unset gives def. A bad value
// gives def and ok = false (the controller then uses its default or
// refuses to start).
func (c *Checker) boolEnv(k string, def bool) (v, ok bool) {
	s := c.F.Get(k, "")
	if s == "" {
		return def, true
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		return def, false
	}
	return b, true
}

// shown is the value to print for an off switch: def, or the quoted bad
// value with a note.
func (c *Checker) shown(k, def string, ok bool) string {
	if ok {
		if v := c.F.Get(k, ""); v != "" {
			return v
		}
		return def
	}
	return fmt.Sprintf("%q (not valid; read as %s)", c.F.Get(k, ""), def)
}

func validDuration(s string) bool {
	d, err := time.ParseDuration(s)
	return err == nil && d >= 0
}

func mustDuration(s string) time.Duration {
	d, _ := time.ParseDuration(s)
	return d
}
