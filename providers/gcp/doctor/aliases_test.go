// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

// withEnv adds env values to the controller service of the fake.
func withEnv(f *fakeAPI, kv map[string]string) {
	svc := f.resp["GET "+runAPI+"projects/p1/locations/us-central1/services/jobvm-controller"].(map[string]any)
	ct := svc["template"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	env := ct["env"].([]map[string]any)
	for k, v := range kv {
		env = append(env, map[string]any{"name": k, "value": v})
	}
	ct["env"] = env
}

func TestImageAliases(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.image-aliases"), provider.Pass, "no image aliases")

	const full = "projects/p1/global/images/family/jobvm-runner-ubuntu-2404-full"
	fullImg := map[string]any{"name": "full-1", "status": "READY", "architecture": "X86_64", "diskSizeGb": "75"}
	f = healthy(srv.URL)
	withEnv(f, map[string]string{"JOBVM_CATALOG": `{"images": {"full": "` + full + `"}}`})
	f.set("GET", computeAPI+full, fullImg)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.image-aliases"), provider.Pass, "full: full-1, x64, 75 GB, x64 jobs only, same project")

	// A per-arch path with the wrong arch, and min_disk_gb below the image size.
	f = healthy(srv.URL)
	withEnv(f, map[string]string{"JOBVM_CATALOG": `{"images": {"full": {"arm64": "` + full + `", "min_disk_gb": 50}}}`})
	f.set("GET", computeAPI+full, fullImg)
	r := runCheck(t, checker(t, f, srv, nil), "gcp.image-aliases")
	want(t, r, provider.Fail, "full/arm64: full-1, x64, 75 GB, wrong arch (want arm64), min_disk_gb 50 is below the image size")

	// A missing image.
	f = healthy(srv.URL)
	withEnv(f, map[string]string{"JOBVM_CATALOG": `{"images": {"full": "` + full + `"}}`})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.image-aliases"), provider.Fail, "not found")

	// An image in another project: the controller needs an image role there.
	const other = "projects/imgs/global/images/family/full"
	f = healthy(srv.URL)
	withEnv(f, map[string]string{"JOBVM_CATALOG": `{"images": {"full": "` + other + `"}}`})
	f.set("GET", computeAPI+other, fullImg)
	f.set("POST", crmAPI+"projects/imgs:getIamPolicy", map[string]any{"bindings": []any{}})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.image-aliases")
	want(t, r, provider.Fail, "the controller has no image right in imgs")
	if r.Fix == "" {
		t.Error("no fix")
	}
	f.set("POST", crmAPI+"projects/imgs:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/compute.imageUser", "members": []string{"serviceAccount:" + ctlSA}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.image-aliases"), provider.Pass, "controller can use it")
	f.set("POST", crmAPI+"projects/imgs:getIamPolicy", &HTTPError{Code: 403})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.image-aliases"), provider.Warn, "cannot read the IAM policy of imgs")

	// A public image project, and allowed_image_paths = ["*"].
	const pub = "projects/ubuntu-os-cloud/global/images/family/ubuntu-2404-lts-amd64"
	f = healthy(srv.URL)
	withEnv(f, map[string]string{"JOBVM_CATALOG": `{"images": {"stock": "` + pub + `"}}`, "JOBVM_IMAGE_PATHS": "*"})
	f.set("GET", computeAPI+pub, map[string]any{"name": "u-1", "status": "READY", "architecture": "X86_64", "diskSizeGb": "10"})
	r = runCheck(t, checker(t, f, srv, nil), "gcp.image-aliases")
	want(t, r, provider.Warn, "JOBVM_IMAGE_PATHS is *")
	want(t, r, provider.Warn, "stock: u-1, x64, 10 GB, x64 jobs only, public")
}

// The JobVM release images are shared on each image (allAuthenticatedUsers),
// not in the project policy: the alias check must not ask for a project role.
func TestPublicImageProjectRelease(t *testing.T) {
	for _, p := range []string{ReleaseImageProject, "ubuntu-os-cloud", "deeplearning-platform-release"} {
		if !publicImageProject(p) {
			t.Errorf("%s: not public", p)
		}
	}
	if publicImageProject("acme-images") {
		t.Errorf("acme-images: public")
	}
}
