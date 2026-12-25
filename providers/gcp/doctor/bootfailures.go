// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.boot-failures (stage first-job): the VMs that the janitor replaced
// for a known boot failure in the last 24 h (event vm.boot_failure,
// internal/server/bootfail.go; docs/runner-lifecycle.md, "Boot failure
// signatures"). A VM of the first job that did not register shows here
// with its class and signature. For the class agent_loader, the check
// also shows the fixed reason text of the loader (details.loader_reason).
// The event never has serial text. The check reads Cloud Logging only.

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

const (
	// bootFailWindow is the time that the check reads.
	bootFailWindow = 24 * time.Hour
	// bootFailMax limits the events that the check reads.
	bootFailMax = 200
)

// The fixes of gcp.boot-failures.
var (
	fixBootLoader = docsurl.Links("read the loader lines of a failed VM (jobvm logs VM_NAME; the newest VM is in the details); " +
		"check that the image has curl, base64, gzip and sha256sum, and that the VM can read the metadata server; " +
		"a SHA-256 mismatch: all controller instances must have the same version (jobvm doctor, gcp.versions); " +
		"as a workaround set agent_delivery = \"direct\" while startup.sh fits in 256 KiB (docs/runner-lifecycle.md, Boot failure signatures)")
	fixBootRefusal = docsurl.Links("a VM refused its job at boot (docs/runner-lifecycle.md, Boot refusals): ")
	fixBootOther   = docsurl.Links("read the serial console of a failed VM (jobvm logs --all VM_NAME; the newest VM is in the details) and the signature table " +
		"(docs/runner-lifecycle.md, Boot failure signatures); a failure of each VM often is a bad runner image")
)

func (c *Checker) bootFailures(ctx context.Context) provider.Result {
	now := c.now()
	since := now.Add(-bootFailWindow)
	install := c.F.Get("JOBVM_INSTALL", c.F.Name)
	rs, err := ReadEvents(ctx, c.API, c.origin(ctx), c.F.Project, install, since, string(events.VMBootFailure), bootFailMax)
	if err != nil {
		return c.apiErr("read events from Cloud Logging", err)
	}
	bySig := map[string]int{}
	loader := map[string]int{} // loader reason -> count
	loaderVMs := 0
	refused := map[string]int{} // refusal reason -> count
	refusalFix := ""            // the next step of the newest refusal
	var newest events.Record
	n := 0
	for _, r := range rs {
		if r.Event != string(events.VMBootFailure) || r.Time.Before(since) {
			continue
		}
		n++
		if r.Time.After(newest.Time) {
			newest = r
		}
		sig, _ := r.Details["signature"].(string)
		bySig[r.Reason+"/"+sig]++
		if r.Reason == string(events.BootAgentRefusal) {
			// Fixed texts of the controller (internal/bootsig): the CLI
			// does not import that closed package.
			why, _ := r.Details["refusal_reason"].(string)
			refused[cmp.Or(why, sig)]++
			if next, _ := r.Details["refusal_next"].(string); next != "" && refusalFix == "" {
				refusalFix = fixBootRefusal + next
			}
		}
		if r.Reason == string(events.BootAgentLoader) {
			loaderVMs++
			why, _ := r.Details["loader_reason"].(string)
			if why == "" {
				why = "no reason in the event"
			}
			loader[why]++
		}
	}
	if n == 0 {
		return pass("no VM boot failure in 24 h")
	}
	var details []string
	for _, k := range slices.Sorted(maps.Keys(bySig)) {
		class, sig, _ := strings.Cut(k, "/")
		details = append(details, fmt.Sprintf("class %s, signature %s: %d VMs", class, sig, bySig[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(refused)) {
		details = append(details, fmt.Sprintf("boot refusal: %s (%d VMs)", k, refused[k]))
	}
	for _, k := range slices.Sorted(maps.Keys(loader)) {
		details = append(details, fmt.Sprintf("agent loader: %s (%d VMs)", k, loader[k]))
	}
	d := "newest: " + newest.Time.UTC().Format(time.RFC3339)
	if newest.VM != "" {
		d += " VM " + newest.VM
	}
	if newest.JobID != "" {
		d += " job " + newest.JobID
	}
	details = append(details, d)
	if len(rs) >= bootFailMax {
		details = append(details, fmt.Sprintf("the check read only the newest %d events", bootFailMax))
	}
	fix := fixBootOther
	if refusalFix != "" {
		fix = refusalFix
	}
	reason := fmt.Sprintf("%d VMs had a known boot failure in 24 h", n)
	if loaderVMs > 0 {
		fix = fixBootLoader
		top := ""
		for k, v := range loader {
			if top == "" || v > loader[top] || v == loader[top] && k < top {
				top = k
			}
		}
		reason = fmt.Sprintf("%d VMs had a known boot failure in 24 h; %d: the agent loader failed: %s", n, loaderVMs, top)
	}
	r := warn(fix, "%s", reason)
	r.Details = details
	return r
}
