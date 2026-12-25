// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	img "github.com/jobvm/cli/internal/image"
	"github.com/jobvm/cli/provider"
)

// --- Image aliases --------------------------------------------------------

// publicImageProjects are the Google public image projects. Each
// authenticated principal can use their images.
// The JobVM release images (ReleaseImageProject) count too: each image
// grants roles/compute.imageUser to allAuthenticatedUsers, and GCP does not
// allow that member in a project policy (images/publish-public.sh).
func publicImageProject(p string) bool {
	return strings.HasSuffix(p, "-cloud") || strings.HasSuffix(p, "-cloud-devel") || p == "deeplearning-platform-release" ||
		p == ReleaseImageProject
}

// imageUseRoles are the roles that give compute.images.useReadOnly.
var imageUseRoles = []string{"roles/compute.imageUser", "roles/compute.instanceAdmin.v1", "roles/compute.instanceAdmin",
	"roles/compute.admin", "roles/compute.storageAdmin", "roles/owner", "roles/editor"}

// aliasImage is the part of an image that the alias check reads.
type aliasImage struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	Architecture string `json:"architecture"`
	DiskSizeGb   string `json:"diskSizeGb"`
}

// imageAliases checks each alias of the catalog (JOBVM_CATALOG "images"):
// the image exists and is READY, a per-arch path has the arch, and the
// controller service account can use the image. The controller creates the
// VMs, so the controller needs the image right; the runner service account
// does not read the image.
func (c *Checker) imageAliases(ctx context.Context) provider.Result {
	var cat struct {
		Images map[string]img.Def `json:"images"`
	}
	if js := c.F.Get("JOBVM_CATALOG", ""); js != "" {
		if err := json.Unmarshal([]byte(js), &cat); err != nil {
			return fail("fix the Terraform variable images, then terraform apply", "JOBVM_CATALOG: %v", err)
		}
	}
	paths := c.F.List("JOBVM_IMAGE_PATHS")
	var r provider.Result
	if len(cat.Images) == 0 {
		r = pass("no image aliases (Terraform variable images); jobs use the default images")
	} else {
		r = pass("%d image aliases are usable", len(cat.Images))
	}
	sa := "serviceAccount:" + c.F.ControllerSA()
	names := make([]string, 0, len(cat.Images))
	for n := range cat.Images {
		names = append(names, n)
	}
	sort.Strings(names)
	var fixes []string
	for _, name := range names {
		d := cat.Images[name]
		if err := d.Check(name); err != nil {
			r.Status = provider.Fail
			r.Details = append(r.Details, err.Error())
			fixes = append(fixes, "correct the alias "+name+" in the Terraform variable images")
			continue
		}
		type ref struct{ arch, path string }
		var refs []ref
		if d.Path != "" {
			refs = append(refs, ref{"", d.Path})
		}
		if d.X64 != "" {
			refs = append(refs, ref{"x64", d.X64})
		}
		if d.Arm64 != "" {
			refs = append(refs, ref{"arm64", d.Arm64})
		}
		for _, x := range refs {
			label := name
			if x.arch != "" {
				label += "/" + x.arch
			}
			st, line, fix := c.aliasPath(ctx, x.arch, x.path, d.MinDiskGB, sa)
			r.Status = core.Worse(r.Status, st)
			r.Details = append(r.Details, label+": "+line)
			if st == provider.Fail || st == provider.Warn {
				r.Items = append(r.Items, provider.Item{Name: label, Problem: line, Severity: core.SeverityOf(st)})
			}
			if fix != "" && !slices.Contains(fixes, fix) {
				fixes = append(fixes, fix)
			}
		}
	}
	for _, p := range paths {
		if strings.TrimSpace(p) == "*" {
			r.Status = core.Worse(r.Status, provider.Warn)
			r.Details = append(r.Details, "JOBVM_IMAGE_PATHS is *: a job can boot any image that the controller can read")
			fixes = append(fixes, "set allowed_image_paths to your image projects, for example projects/P/global/images/*")
		}
	}
	switch r.Status {
	case provider.Fail:
		r.Reason = "an image alias is missing, not ready, of the wrong arch, or not usable by the controller"
	case provider.Warn:
		r.Reason = "an image alias needs attention"
	}
	r.Fix, r.Steps = strings.Join(fixes, "; "), fixes
	return r
}

// aliasPath checks one image path of an alias. arch is "" for a path of each arch.
func (c *Checker) aliasPath(ctx context.Context, arch, path string, minDisk int, sa string) (provider.Status, string, string) {
	p := img.Normalize(path)
	parts := strings.Split(p, "/")
	if len(parts) < 5 || parts[0] != "projects" || parts[2] != "global" || parts[3] != "images" {
		return provider.Fail, p + ": not an image path", "use projects/P/global/images/family/F or projects/P/global/images/NAME"
	}
	project := parts[1]
	var im aliasImage
	if err := c.API.Get(ctx, computeAPI+p, &im); err != nil {
		switch {
		case IsNotFound(err):
			return provider.Fail, p + ": not found", "build the image or fix the path in images"
		case c.selfDenied(err):
			return provider.Fail, p + ": the controller has no permission to read the image", "grant roles/compute.imageUser on project " + project + " to " + c.F.ControllerSA()
		case IsDenied(err):
			// The refused read is of the account that runs the check. It
			// does not prove that the controller cannot use the image.
			return provider.Warn, p + ": not checked, no permission to read the image", "check that " + c.F.ControllerSA() + " has roles/compute.imageUser on project " + project
		}
		return provider.Fail, fmt.Sprintf("%s: %v", p, err), fixRead
	}
	gb, _ := strconv.Atoi(im.DiskSizeGb)
	have := map[string]string{"X86_64": "x64", "ARM64": "arm64"}[im.Architecture]
	line := fmt.Sprintf("%s, %s, %d GB", im.Name, cmp.Or(have, "no arch field"), gb)
	st, fix := provider.Pass, ""
	switch {
	case im.Status != "READY":
		st, line = provider.Fail, line+", status "+im.Status
		fix = "wait for the image build, or fix the path in images"
	case arch != "" && have != "" && have != arch:
		st, line = provider.Fail, line+", wrong arch (want "+arch+")"
		fix = "put the image under its arch key in images"
	case arch == "" && have != "":
		line += ", " + have + " jobs only"
	}
	if minDisk > 0 && gb > minDisk {
		st = core.Worse(st, provider.Warn)
		line += fmt.Sprintf(", min_disk_gb %d is below the image size (the controller uses %d)", minDisk, gb)
		if fix == "" {
			fix = fmt.Sprintf("set min_disk_gb of the alias to %d or more in the Terraform variable images", gb)
		}
	}
	// The controller needs compute.images.useReadOnly on the image.
	switch {
	case project == c.F.Project:
		line += ", same project"
	case publicImageProject(project):
		line += ", public"
	default:
		ok, known := c.canUseImage(ctx, project, p, sa)
		switch {
		case ok:
			line += ", controller can use it"
		case !known:
			st = core.Worse(st, provider.Warn)
			line += ", cannot read the IAM policy of " + project
			if fix == "" {
				fix = "check that " + c.F.ControllerSA() + " has roles/compute.imageUser on project " + project
			}
		default:
			st = provider.Fail
			line += ", the controller has no image right in " + project
			fix = "gcloud projects add-iam-policy-binding " + project + " --member=" + sa + " --role=roles/compute.imageUser"
		}
	}
	return st, line, fix
}

// canUseImage tells if the member has an image role on the project or on
// the image. known is false when no policy was readable.
func (c *Checker) canUseImage(ctx context.Context, project, path, member string) (ok, known bool) {
	var pp policy
	if err := c.API.Post(ctx, crmAPI+"projects/"+project+":getIamPolicy", map[string]any{}, &pp); err == nil {
		known = true
		if hasAny(pp.roles(member), imageUseRoles) {
			return true, true
		}
	}
	// An image path (not a family) can have its own policy.
	if !strings.Contains(path, "/family/") {
		var ip policy
		if err := c.API.Get(ctx, computeAPI+path+"/getIamPolicy", &ip); err == nil {
			known = true
			if hasAny(ip.roles(member), imageUseRoles) {
				return true, true
			}
		}
	}
	return false, known
}

func hasAny(have, want []string) bool {
	for _, w := range want {
		if slices.Contains(have, w) {
			return true
		}
	}
	return false
}
