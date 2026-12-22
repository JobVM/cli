// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// bootEvent is one vm.boot_failure line of Cloud Logging.
func bootEvent(ago time.Duration, class, sig, loaderReason string) map[string]any {
	d := map[string]any{"signature": sig, "age_s": 360}
	if loaderReason != "" {
		d["loader_error"] = "metadata_read"
		d["loader_reason"] = loaderReason
	}
	return map[string]any{"timestamp": ts(ago), "severity": "WARNING", "jsonPayload": map[string]any{
		"jobvm_event": 1, "event": "vm.boot_failure", "reason": class, "install": "jobvm",
		"vm": "jobvm-71", "job_id": "71", "details": d}}
}

// refusalEvent is one vm.boot_failure line of a boot refusal.
func refusalEvent(ago time.Duration, code, why, next string) map[string]any {
	e := bootEvent(ago, "agent_refusal", code, "")
	d := e["jsonPayload"].(map[string]any)["details"].(map[string]any)
	d["refusal_error"], d["refusal_reason"], d["refusal_next"] = code, why, next
	return e
}

func TestBootFailures(t *testing.T) {
	const why = "cannot read the metadata key jobvm-agent-gz (curl exit 22)"
	for _, tc := range []struct {
		name   string
		events []any
		status provider.Status
		reason string
		detail string
		fix    string
	}{
		{name: "none", status: provider.Pass, reason: "no VM boot failure in 24 h"},
		{name: "kernel", events: []any{bootEvent(time.Hour, "kernel", "kernel_panic", "")}, status: provider.Warn,
			reason: "1 VMs had a known boot failure in 24 h", detail: "class kernel, signature kernel_panic: 1 VMs", fix: "--all"},
		{name: "agent loader", events: []any{
			bootEvent(time.Hour, "agent_loader", "agent_loader_fatal", why),
			bootEvent(2*time.Hour, "agent_loader", "agent_loader_fatal", why),
			bootEvent(3*time.Hour, "network", "nic_tx_timeout", ""),
		}, status: provider.Warn,
			reason: "3 VMs had a known boot failure in 24 h; 2: the agent loader failed: " + why,
			detail: "agent loader: " + why + " (2 VMs)", fix: "sha256sum"},
		{name: "boot refusal", events: []any{
			refusalEvent(time.Hour, "firewall_missing", "the runner image has no nft", "Install nftables in the image."),
			refusalEvent(2*time.Hour, "firewall_missing", "the runner image has no nft", "Install nftables in the image."),
		}, status: provider.Warn, reason: "2 VMs had a known boot failure in 24 h",
			detail: "boot refusal: the runner image has no nft (2 VMs)", fix: "Install nftables in the image."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := statusServer(t, 200)
			f := healthy(srv.URL)
			f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": tc.events})
			r := runCheck(t, checker(t, f, srv, nil), "gcp.boot-failures")
			want(t, r, tc.status, tc.detail)
			if !strings.Contains(r.Reason, tc.reason) {
				t.Errorf("reason %q, want %q", r.Reason, tc.reason)
			}
			if !strings.Contains(r.Fix, tc.fix) {
				t.Errorf("fix %q, want %q in it", r.Fix, tc.fix)
			}
			if tc.status == provider.Warn && !strings.Contains(strings.Join(r.Details, "|"), "VM jobvm-71 job 71") {
				t.Errorf("details %q: no newest VM", r.Details)
			}
		})
	}
}

// gcp.boot-failures belongs to the first-job stage.
func TestBootFailuresStage(t *testing.T) {
	if s := core.StageOf("gcp.boot-failures"); s != core.FirstJob {
		t.Errorf("stage %s, want first-job", s)
	}
	if s := core.StageOf("gcp.features"); s != core.Deployed {
		t.Errorf("gcp.features: stage %s, want deployed", s)
	}
}
