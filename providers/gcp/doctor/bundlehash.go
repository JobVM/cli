// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/bundlecheck"
	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// bundleHashDoc is the page of the bundle hash check.
var bundleHashDoc = docsurl.Links(`docs/security.md, "Bundle hash check"`)

// bundleHash is the check gcp.bundle-hash (R-SR-2): it reports the mode
// of the bundle hash check (Terraform bundle_hash_check) and if the VMs
// get the release SHA-256 of each bundle. The controller reports it on
// GET /version (bundle_hash_check). PASS: the VMs check each bundle.
// WARN: the check is off, a bundle runs with no check (warn), or the
// controller does not report it. FAIL: enforce, and a bundle has no
// release hash: the VMs refuse that bundle.
func (c *Checker) bundleHash(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	if c.F.Service == nil {
		return skip("controller service unknown")
	}
	v := c.readVersions(ctx)
	if v.CacheBundlePath == "" && v.OtelcolPath == "" {
		return pass("the VMs download no bundle (no cache bundle, no collector bundle)")
	}
	bc := v.BundleCheck
	if bc == nil {
		why := "the controller does not report the bundle hash check (a controller before the check)"
		if v.ControllerErr != "" {
			why = "the controller does not answer GET /version: " + v.ControllerErr
		}
		return warn(docsurl.Links("upgrade the controller (docs/upgrade.md); ")+bundleHashDoc,
			"%s; the VMs can unpack a changed bundle of the bucket", why)
	}
	details := []string{"mode: " + bc.Mode, "state: " + bc.State}
	if s := c.F.Get("JOBVM_BUNDLE_HASH_CHECK", ""); s != "" {
		details = append(details, "bundle_hash_check: "+s)
	}
	var missing []string
	for _, k := range slices.Sorted(maps.Keys(bc.Hashed)) {
		d := k + ": release hash"
		if !bc.Hashed[k] {
			missing = append(missing, k)
			d = k + ": no release hash"
			if w := bc.Why[k]; w != "" {
				d += " (" + core.Trunc(w, 120) + ")"
			}
		}
		details = append(details, d)
	}
	if w := bc.Why[""]; w != "" {
		details = append(details, "why: "+core.Trunc(w, 160))
	}
	if bc.Error != "" {
		details = append(details, readErrs.Line("error: "+core.Trunc(bc.Error, 160)))
	}
	none := bc.State == bundlecheck.StateNone || bc.State == bundlecheck.StateError
	if none && len(missing) == 0 {
		missing = []string{"each bundle"}
	}
	var r provider.Result
	switch {
	case bc.Mode == bundlecheck.ModeOff:
		r = warn(`set bundle_hash_check = "auto" (`+bundleHashDoc+")",
			"bundle_hash_check = off: the VMs unpack the bundles of the bucket with no SHA-256 check")
	case bc.State == bundlecheck.StatePending:
		r = warn("run jobvm doctor again in a minute",
			"the controller has not read the release manifest yet")
	case bc.Mode == bundlecheck.ModeEnforce && len(missing) > 0:
		r = fail(`upload the release bundles of the controller version (jobvm doctor --only gcp.versions), or set bundle_hash_check = "warn" for your own bundles (`+bundleHashDoc+")",
			"bundle_hash_check = enforce, but the VMs get no release hash for %s: the VMs refuse it, and jobs run without it", strings.Join(missing, ", "))
	case len(missing) > 0:
		r = warn(`use a release controller and the release bundles, then bundle_hash_check = "auto" (`+bundleHashDoc+")",
			"bundle_hash_check = %s: the VMs use %s with no SHA-256 check", bc.Mode, strings.Join(missing, ", "))
	default:
		r = pass("bundle_hash_check = %s: the VMs check the SHA-256 of each bundle against the release manifest", bc.Mode)
	}
	r.Details = append(details, r.Details...)
	return r
}
