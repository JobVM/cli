// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// --- CMEK (terraform/cmek.tf, docs/cmek.md) -----------------------------

const kmsAPI = "https://cloudkms.googleapis.com/v1/"

// kmsRole is the role that a service agent needs on the key.
const kmsRole = "roles/cloudkms.cryptoKeyEncrypterDecrypter"

// cmek checks the key of JOBVM_KMS_KEY: it is enabled and in the region,
// the service agents of the project can use it, and the buckets and the
// Artifact Registry repositories use it. The check reads no key material.
func (c *Checker) cmek(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	key := c.F.Get("JOBVM_KMS_KEY", "")
	parts := strings.Split(key, "/")
	if len(parts) != 8 || parts[0] != "projects" || parts[2] != "locations" || parts[4] != "keyRings" || parts[6] != "cryptoKeys" {
		return fail("set kms_key to projects/P/locations/L/keyRings/R/cryptoKeys/K and terraform apply", "JOBVM_KMS_KEY %q is not a key name", key)
	}
	fix := docsurl.Links("terraform apply (cmek.tf); see docs/cmek.md")
	var problems, details []string
	if loc := parts[3]; loc != c.F.Region {
		problems = append(problems, fmt.Sprintf("the key is in %s, not in the region %s", loc, c.F.Region))
	}
	var k struct {
		Purpose string `json:"purpose"`
		Primary struct {
			State string `json:"state"`
		} `json:"primary"`
	}
	switch err := c.API.Get(ctx, kmsAPI+key, &k); {
	case IsNotFound(err):
		return fail(docsurl.Links("create the key or fix kms_key; see docs/cmek.md"), "key %s not found", key)
	case IsDenied(err):
		details = append(details, readErrs.Line("cannot read the key (roles/cloudkms.viewer on the key shows its state)"))
	case err != nil:
		return c.apiErr("get key", err)
	default:
		if k.Purpose != "" && k.Purpose != "ENCRYPT_DECRYPT" {
			problems = append(problems, "the key purpose is "+k.Purpose+", not ENCRYPT_DECRYPT")
		}
		if k.Primary.State != "ENABLED" {
			problems = append(problems, "the primary key version is "+cmp.Or(k.Primary.State, "missing")+": new disks and objects fail")
		}
	}

	// The service agents need the role on the key.
	var proj struct {
		Number string `json:"projectNumber"`
	}
	if err := c.API.Get(ctx, crmAPI+"projects/"+c.F.Project, &proj); err != nil || proj.Number == "" {
		details = append(details, readErrs.Line("project number unknown: service agent roles not checked"))
	} else {
		agents := map[string]string{
			"Compute Engine": "serviceAccount:service-" + proj.Number + "@compute-system.iam.gserviceaccount.com",
			"Cloud Storage":  "serviceAccount:service-" + proj.Number + "@gs-project-accounts.iam.gserviceaccount.com",
		}
		if c.F.Get("JOBVM_DOCKER_CACHE", "") != "" || c.F.Get("JOBVM_REGISTRY_MIRRORS", "") != "" {
			agents["Artifact Registry"] = "serviceAccount:service-" + proj.Number + "@gcp-sa-artifactregistry.iam.gserviceaccount.com"
		}
		var p policy
		switch err := c.API.Post(ctx, kmsAPI+key+":getIamPolicy", map[string]any{}, &p); {
		case IsDenied(err):
			details = append(details, readErrs.Line("cannot read the IAM policy of the key: service agent roles not checked"))
		case err != nil:
			return c.apiErr("get key IAM policy", err)
		default:
			names := make([]string, 0, len(agents))
			for n := range agents {
				names = append(names, n)
			}
			slices.Sort(names)
			for _, n := range names {
				if !slices.Contains(p.roles(agents[n]), kmsRole) {
					problems = append(problems, fmt.Sprintf("the %s service agent has no %s on the key (%s)", n, kmsRole, strings.TrimPrefix(agents[n], "serviceAccount:")))
				}
			}
		}
	}

	// The buckets: the default key.
	for _, b := range []string{c.F.Get("JOBVM_CACHE_BUCKET", ""), c.F.Get("JOBVM_STATE_BUCKET", "")} {
		if b == "" {
			continue
		}
		var bk struct {
			Encryption struct {
				DefaultKmsKeyName string `json:"defaultKmsKeyName"`
			} `json:"encryption"`
		}
		if err := c.API.Get(ctx, storageAPI+"b/"+b, &bk); err != nil {
			details = append(details, readErrs.Line("bucket "+b+": "+err.Error()))
			continue
		}
		if bk.Encryption.DefaultKmsKeyName != key {
			problems = append(problems, "bucket "+b+" has no default key "+parts[7])
		}
	}

	// The Artifact Registry repositories: the key is fixed at create.
	var repos []string
	if v := c.F.Get("JOBVM_DOCKER_CACHE", ""); v != "" {
		if r, err := dockerCacheRepo(v); err == nil {
			repos = append(repos, r)
		}
	}
	if ms, err := parseMirrors(c.F.Get("JOBVM_REGISTRY_MIRRORS", "")); err == nil {
		for _, m := range ms {
			repos = append(repos, m.Name)
		}
	}
	for _, r := range repos {
		var repo struct {
			KmsKeyName string `json:"kmsKeyName"`
		}
		if err := c.API.Get(ctx, artifactAPI+r, &repo); err != nil {
			details = append(details, readErrs.Line("repository "+lastPart(r)+": "+err.Error()))
			continue
		}
		if repo.KmsKeyName != key {
			problems = append(problems, "repository "+lastPart(r)+" has no CMEK (terraform apply replaces it; its data is lost)")
		}
	}
	if len(problems) > 0 {
		r := fail(fix, "%s", problems[0])
		r.Items = core.FactItems(provider.Medium, problems...)
		r.Details = append(problems[1:], details...)
		return r
	}
	r := pass("key %s in %s: service agents, %d buckets and %d repositories use it", parts[7], parts[3], countNonEmpty(c.F.Get("JOBVM_CACHE_BUCKET", ""), c.F.Get("JOBVM_STATE_BUCKET", "")), len(repos))
	r.Details = details
	if len(details) > 0 {
		r.Status = provider.Warn
		r.Fix = "give the doctor account roles/cloudkms.viewer on the key"
	}
	return r
}

func countNonEmpty(ss ...string) int {
	n := 0
	for _, s := range ss {
		if s != "" {
			n++
		}
	}
	return n
}
