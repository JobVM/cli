// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/jobvm/cli/internal/bundlecheck"
	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/version"
	"github.com/jobvm/cli/provider"
)

// Versions are the release versions of the parts of one install
// (docs/upgrade.md). All parts of one install must have the same version.
type Versions struct {
	// Controller is the version that the controller binary reports on
	// GET /version. "" when unknown; see ControllerErr.
	Controller    string
	ControllerErr string
	// Module is JOBVM_VERSION of the service: the jobvm_version of the
	// Terraform module. "" for a module before 0.1.0.
	Module string
	// Image is the container image of the service.
	Image string
	// CacheBundle is the version folder of the jobvm-cache bundle path.
	// "" when the cache is off.
	CacheBundle, CacheBundlePath string
	// Otelcol is the version folder of the jobvm-otelcol bundle path. ""
	// when the VMs do not use jobvm-otelcol.
	Otelcol, OtelcolPath string
	// ArtifactsBucket is the bucket of the bundles (JOBVM_STATE_BUCKET).
	ArtifactsBucket string
	// ManifestPin is the manifest_pin of GET /version: false for a
	// controller that does not copy bundles from the release. Nil when
	// unknown.
	ManifestPin *bool
	// BundleCheck is the bundle_hash_check of GET /version (the bundle
	// hash check, gcp.bundle-hash). Nil: a controller before the check.
	BundleCheck *bundlecheck.Status
	// AgentDelivery is the agent_delivery of GET /version (gcp.features).
	// Nil: a controller before the agent loader.
	AgentDelivery *AgentDelivery
}

// AgentDelivery is the delivery of the Linux agent that the controller
// reports on GET /version (server.AgentDelivery): the modes and the
// sizes only.
type AgentDelivery struct {
	Requested          string `json:"requested"`
	Mode               string `json:"mode"`
	Forced             bool   `json:"forced"`
	AgentBytes         int    `json:"agent_bytes"`
	StartupScriptBytes int    `json:"startup_script_bytes"`
	AgentGzBytes       int    `json:"agent_gz_bytes"`
}

// bundleFolder returns VERSION of gs://BUCKET/PREFIX/VERSION/FILE.
func bundleFolder(path, prefix string) string {
	_, rest, ok := strings.Cut(path, "/"+prefix+"/")
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, "/")
	return v
}

// versionAnswer is the answer of GET /version (server.go, version).
type versionAnswer struct {
	Version     string              `json:"version"`
	ManifestPin *bool               `json:"manifest_pin"`
	BundleCheck *bundlecheck.Status `json:"bundle_hash_check"`
	AgentDel    *AgentDelivery      `json:"agent_delivery"`
}

// controllerInfo calls GET base/version. ManifestPin and BundleCheck of
// the answer are nil for a controller that does not report them.
func controllerInfo(ctx context.Context, hc *http.Client, base string) (versionAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/version", nil)
	if err != nil {
		return versionAnswer{}, err
	}
	progress.Say(ctx, "asks the controller")
	resp, err := hc.Do(req)
	if err != nil {
		return versionAnswer{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return versionAnswer{}, fmt.Errorf("no /version: a controller before 0.1.0")
	}
	if resp.StatusCode != http.StatusOK {
		return versionAnswer{}, fmt.Errorf("GET /version: HTTP %d", resp.StatusCode)
	}
	var out versionAnswer
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	if err := json.Unmarshal(b, &out); err != nil || out.Version == "" {
		return versionAnswer{}, fmt.Errorf("GET /version: not a version answer")
	}
	return out, nil
}

// ControllerVersion is the version that the controller at base reports, or
// "" when it reports none.
func ControllerVersion(ctx context.Context, hc *http.Client, base string) string {
	a, err := controllerInfo(ctx, hc, base)
	if err != nil {
		return ""
	}
	return a.Version
}

// ReadVersions reads the versions from the facts and from the controller.
func ReadVersions(ctx context.Context, hc *http.Client, f *Facts) Versions {
	v := Versions{
		Module:          f.Get("JOBVM_VERSION", ""),
		CacheBundlePath: f.Get("JOBVM_CACHE_BUNDLE", ""),
		OtelcolPath:     f.Get("JOBVM_VM_OTELCOL_BUNDLE", ""),
		ArtifactsBucket: f.Get("JOBVM_STATE_BUCKET", ""),
	}
	if f.Service != nil && len(f.Service.Template.Containers) > 0 {
		v.Image = f.Service.Template.Containers[0].Image
	}
	v.CacheBundle = bundleFolder(v.CacheBundlePath, "jobvm-cache")
	if f.Get("JOBVM_VM_COLLECTOR", "") == "jobvm" || v.OtelcolPath != "" {
		v.Otelcol = bundleFolder(v.OtelcolPath, "jobvm-otelcol")
	}
	if v.ArtifactsBucket == "" {
		// An older service has no JOBVM_STATE_BUCKET: take the bundle bucket.
		for _, p := range []string{v.CacheBundlePath, v.OtelcolPath} {
			if b, _, ok := strings.Cut(strings.TrimPrefix(p, "gs://"), "/"); ok && strings.HasPrefix(p, "gs://") {
				v.ArtifactsBucket = b
				break
			}
		}
	}
	if u := f.ControllerURL(); u != "" && hc != nil {
		a, err := controllerInfo(ctx, hc, u)
		if err != nil {
			v.ControllerErr = err.Error()
		}
		v.Controller, v.ManifestPin, v.BundleCheck, v.AgentDelivery = a.Version, a.ManifestPin, a.BundleCheck, a.AgentDel
	} else {
		v.ControllerErr = "controller URL unknown"
	}
	return v
}

// Release returns the version of the install: the controller binary,
// else the module.
func (v Versions) Release() string {
	if v.Controller != "" && v.Controller != version.Dev {
		return v.Controller
	}
	return v.Module
}

// Parts lists the parts that have a version, in print order.
func (v Versions) Parts() [][2]string {
	var out [][2]string
	add := func(name, ver string) {
		if ver != "" {
			out = append(out, [2]string{name, ver})
		}
	}
	add("controller", v.Controller)
	add("module", v.Module)
	add("cache bundle", v.CacheBundle)
	add("collector bundle", v.Otelcol)
	return out
}

// Mismatch lists the parts whose version differs from the release.
func (v Versions) Mismatch() []string {
	rel := v.Release()
	var out []string
	for _, p := range v.Parts() {
		if rel != "" && !version.Same(p[1], rel) {
			out = append(out, fmt.Sprintf("%s %s", p[0], p[1]))
		}
	}
	return out
}

// BundleObjects returns the bundle objects that the install uses, as
// bucket and object name, one for each arch.
func (v Versions) BundleObjects() [][3]string {
	var out [][3]string
	for _, p := range []struct{ name, path string }{{"cache bundle", v.CacheBundlePath}, {"collector bundle", v.OtelcolPath}} {
		if p.path == "" {
			continue
		}
		for _, arch := range []string{"x64", "arm64"} {
			obj := strings.ReplaceAll(p.path, "{arch}", arch)
			bk, name, ok := strings.Cut(strings.TrimPrefix(obj, "gs://"), "/")
			if ok {
				out = append(out, [3]string{p.name + " " + arch, bk, name})
			}
		}
	}
	return out
}

// ObjectExists tells if a GCS object exists. A read error other than 404
// returns the error.
func ObjectExists(ctx context.Context, api API, bucket, name string) (bool, error) {
	var o struct {
		Size string `json:"size"`
	}
	err := api.Get(ctx, storageAPI+"b/"+url.PathEscape(bucket)+"/o/"+url.PathEscape(name), &o)
	if IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// versions is the check gcp.versions: the controller, the module, the
// cache bundle and the collector bundle have the same release version,
// and the collector bundle exists (gcp.cache checks the cache bundle).
func (c *Checker) versions(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	if c.F.Service == nil {
		return skip("controller service unknown")
	}
	v := c.readVersions(ctx)
	var details []string
	for _, p := range v.Parts() {
		details = append(details, p[0]+": "+p[1])
	}
	if v.ControllerErr != "" {
		details = append(details, readErrs.Line("controller: "+v.ControllerErr))
	}
	if v.Image != "" {
		details = append(details, "image: "+v.Image)
	}
	if v.ManifestPin != nil && !*v.ManifestPin && c.F.Get("JOBVM_RELEASE_BASE_URL", "") != "" {
		details = append(details, "controller: no manifest pin; it does not copy the bundles from the release")
	}
	fix := "jobvm upgrade --to " + v.Release() + docsurl.Links(" --dry-run; docs/upgrade.md")
	rel := v.Release()
	var r provider.Result
	switch {
	case rel == "" || rel == version.Dev:
		r = warn(docsurl.Links("build the image with --build-arg JOBVM_VERSION and set jobvm_version (docs/upgrade.md)"),
			"the install has no release version (a build before 0.1.0 or a dev build)")
	case len(v.Mismatch()) > 0:
		r = warn(fix, "version mismatch: release %s; %s", rel, strings.Join(v.Mismatch(), ", "))
		r.Items = core.FactItems(provider.Medium, v.Mismatch()...)
	case v.Controller == "":
		r = warn(fix, "the controller does not report its version; module %s", rel)
	default:
		r = pass("all parts are %s", rel)
	}
	// The collector bundle objects (the cache bundle is in gcp.cache).
	if v.OtelcolPath != "" {
		for _, o := range v.BundleObjects() {
			if !strings.HasPrefix(o[0], "collector") {
				continue
			}
			ok, err := ObjectExists(ctx, c.API, o[1], o[2])
			switch {
			case err != nil:
				details = append(details, readErrs.Line(o[0]+": "+core.Trunc(err.Error(), 80)))
			case !ok:
				details = append(details, o[0]+": missing gs://"+o[1]+"/"+o[2])
				if r.Status == provider.Pass {
					r = warn(c.bundleFix(ctx, "otelcol/build.sh out gs://"+o[1]+"/jobvm-otelcol/"+v.Otelcol, "no jobvm-otelcol"), "collector bundle missing; the VMs run without jobvm-otelcol")
				}
			}
		}
	}
	r.Details = append(details, r.Details...)
	return r
}

// readVersions is ReadVersions with c.HTTP, one time for each Checker.
func (c *Checker) readVersions(ctx context.Context) Versions {
	v, _ := c.memo("versions", func() (any, error) { return ReadVersions(ctx, c.HTTP, c.F), nil })
	return v.(Versions)
}
