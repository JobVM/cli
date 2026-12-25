// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/identity"
	"github.com/jobvm/cli/provider"
)

// --- Runtime attestation key (terraform/runtime_attestation.tf) ----------

// attestKeyVersionRe is a Cloud KMS key version name (the same form as
// gcp.KMSKeyVersionRe).
var attestKeyVersionRe = regexp.MustCompile(`^(projects/[^/]+/locations/[^/]+/keyRings/[^/]+/cryptoKeys/[^/]+)/cryptoKeyVersions/[0-9]+$`)

// attestAlgorithms are the algorithms that the KMS signer accepts
// (providers/gcp/kmssign.go).
var attestAlgorithms = []string{
	"EC_SIGN_P256_SHA256",
	"RSA_SIGN_PKCS1_2048_SHA256",
	"RSA_SIGN_PKCS1_3072_SHA256",
	"RSA_SIGN_PKCS1_4096_SHA256",
}

// attestSignRole is the role of the controller on the key: sign, and get
// the public key.
const attestSignRole = "roles/cloudkms.signerVerifier"

// attestWriteRoles are bucket roles that can overwrite or delete an
// object. The controller must have none of them on attestations/.
var attestWriteRoles = []string{
	"roles/storage.admin",
	"roles/storage.objectAdmin",
	"roles/storage.objectUser",
	"roles/storage.legacyBucketOwner",
	"roles/storage.legacyBucketWriter",
}

// condPolicy is an IAM policy (version 3) with the condition expressions.
type condPolicy struct {
	Bindings []struct {
		Role      string   `json:"role"`
		Members   []string `json:"members"`
		Condition *struct {
			Title      string `json:"title"`
			Expression string `json:"expression"`
		} `json:"condition"`
	} `json:"bindings"`
}

// attestKey checks the runtime attestation (env JOBVM_ATTEST,
// JOBVM_ATTEST_KEY; the design notes): the key
// version exists, is enabled and has an algorithm that the signer
// accepts; the controller service account has the sign role on the key;
// the runner and the repository service accounts have no role on the
// key; and the controller can only create objects in attestations/ of
// the profiles bucket. The check reads
// no key material and no signature. Off (the default) is a PASS, as in
// gcp.osv-scan: an install does not get a WARN for a feature that it did
// not turn on.
func (c *Checker) attestKey(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	if c.F.Get("JOBVM_ATTEST", "false") != "true" {
		return pass("runtime attestation is off (default): the controller signs no attestation; runtime_attestation = true turns it on")
	}
	key := c.F.Get("JOBVM_ATTEST_KEY", "")
	if key == "dry-run" {
		return warn("set runtime_attestation_kms_key, or remove JOBVM_ATTEST_KEY=dry-run, and terraform apply",
			"dry run: the envelopes have no signature (event job.attestation reason unsigned)")
	}
	m := attestKeyVersionRe.FindStringSubmatch(key)
	if m == nil {
		return fail("set runtime_attestation_kms_key to projects/P/locations/L/keyRings/R/cryptoKeys/K/cryptoKeyVersions/N and terraform apply",
			"JOBVM_ATTEST_KEY %q is not a key version", key)
	}
	cryptoKey := m[1]
	fix := "terraform apply (runtime_attestation.tf)"
	var problems, warns, details []string

	// The key version: state and algorithm.
	var kv struct {
		State     string `json:"state"`
		Algorithm string `json:"algorithm"`
	}
	switch err := c.API.Get(ctx, kmsAPI+key, &kv); {
	case IsNotFound(err):
		return fail("create the key or fix runtime_attestation_kms_key", "key version %s not found", key)
	case IsDenied(err):
		details = append(details, readErrs.Line("cannot read the key version (roles/cloudkms.viewer on the key shows its state and algorithm)"))
	case err != nil:
		return c.apiErr("get key version", err)
	default:
		if kv.State != "ENABLED" {
			problems = append(problems, "the key version is "+cmp.Or(kv.State, "in an unknown state")+": the controller cannot sign (event job.attestation reason error)")
		}
		if !slices.Contains(attestAlgorithms, kv.Algorithm) {
			problems = append(problems, "the algorithm is "+cmp.Or(kv.Algorithm, "unknown")+", not EC_SIGN_P256_SHA256 or RSA_SIGN_PKCS1_*_SHA256: the signer stops")
		}
	}

	// The IAM policy of the key.
	ctl := "serviceAccount:" + c.F.ControllerSA()
	var kp condPolicy
	switch err := c.API.Post(ctx, kmsAPI+cryptoKey+":getIamPolicy", map[string]any{"options": map[string]any{"requestedPolicyVersion": 3}}, &kp); {
	case IsDenied(err):
		details = append(details, readErrs.Line("cannot read the IAM policy of the key: the roles on the key are not checked"))
	case err != nil:
		return c.apiErr("get key IAM policy", err)
	default:
		if !slices.Contains(kp.roles(ctl, false), attestSignRole) {
			problems = append(problems, fmt.Sprintf("the controller service account has no %s on the key: it cannot sign", attestSignRole))
		}
		others := []string{c.F.RunnerSA()}
		if am, err := identity.Parse(c.F.Get("JOBVM_REPO_SERVICE_ACCOUNTS", ""), nil); err == nil && am != nil {
			others = append(others, am.Accounts()...)
		}
		for _, sa := range others {
			if sa == "" {
				continue
			}
			if r := kp.roles("serviceAccount:"+sa, true); len(r) > 0 {
				problems = append(problems, fmt.Sprintf("%s has %s on the key: job code can sign a false attestation", sa, strings.Join(r, ", ")))
			}
		}
	}

	// The profiles bucket: create only in attestations/.
	bucket, _, _ := strings.Cut(strings.TrimPrefix(c.F.Get("JOBVM_EBPF_UPLOAD_URL", ""), "gs://"), "/")
	if !strings.HasPrefix(c.F.Get("JOBVM_EBPF_UPLOAD_URL", ""), "gs://") || bucket == "" {
		problems = append(problems, "JOBVM_ATTEST=true, but JOBVM_EBPF_UPLOAD_URL names no bucket: the controller does not start")
	} else {
		var bp condPolicy
		switch err := c.API.Get(ctx, storageAPI+"b/"+url.PathEscape(bucket)+"/iam?optionsRequestedPolicyVersion=3", &bp); {
		case IsDenied(err):
			details = append(details, readErrs.Line("cannot read the IAM policy of gs://"+bucket+": the create-only rule is not checked"))
		case err != nil:
			return c.apiErr("get bucket IAM policy", err)
		default:
			p, w := bp.attestCreateOnly(ctl, "serviceAccount:"+c.F.RunnerSA())
			problems = append(problems, p...)
			warns = append(warns, w...)
		}
	}

	if len(problems) > 0 {
		r := fail(fix, "%s", problems[0])
		r.Items = append(core.FactItems(provider.High, problems...), core.FactItems(provider.Medium, warns...)...)
		r.Details = append(append(problems[1:], warns...), details...)
		return r
	}
	if len(warns) > 0 {
		r := warn("set ebpf_profiles_legacy_upload = false after the runner images upload with the signed policy, and terraform apply", "%s", warns[0])
		r.Items = core.FactItems(provider.Medium, warns...)
		r.Details = append(warns[1:], details...)
		return r
	}
	r := pass("key %s (%s): only the controller signs; attestations/ is create-only", lastPart(cryptoKey), cmp.Or(kv.Algorithm, "algorithm not read"))
	r.Details = details
	if len(details) > 0 {
		r.Status = provider.Warn
		r.Fix = "give the doctor account roles/cloudkms.viewer on the key and roles/storage.legacyBucketReader on the profiles bucket"
	}
	return r
}

// roles returns the roles of a member. withCond false: only bindings
// without a condition; true: all bindings.
func (p *condPolicy) roles(member string, withCond bool) []string {
	var out []string
	for _, b := range p.Bindings {
		if b.Condition != nil && !withCond {
			continue
		}
		if slices.Contains(b.Members, member) && !slices.Contains(out, b.Role) {
			out = append(out, b.Role)
		}
	}
	slices.Sort(out)
	return out
}

// attestCreateOnly checks the bucket policy for attestations/. The
// controller needs objectCreator with a condition on attestations/, and
// no role that can overwrite or delete there. The runner service account
// with an unconditional create role (ebpf_profiles_legacy_upload) can
// create an object in attestations/ first: no false signature, but the
// controller then cannot write the attestation (reason exists). That is
// a warning.
func (p *condPolicy) attestCreateOnly(ctl, runner string) (problems, warns []string) {
	create := false
	for _, b := range p.Bindings {
		cond := ""
		if b.Condition != nil {
			cond = b.Condition.Expression
		}
		// A binding covers attestations/ when it has no condition, or a
		// condition that names attestations/.
		covers := b.Condition == nil || strings.Contains(cond, "/objects/attestations/")
		if slices.Contains(b.Members, ctl) {
			if b.Role == "roles/storage.objectCreator" && b.Condition != nil && strings.Contains(cond, "/objects/attestations/") {
				create = true
			}
			if covers && slices.Contains(attestWriteRoles, b.Role) {
				problems = append(problems, "the controller service account has "+b.Role+" on attestations/: it can overwrite or delete an attestation")
			}
			if b.Role == "roles/storage.objectCreator" && b.Condition == nil {
				create = true
			}
		}
		if slices.Contains(b.Members, runner) {
			if covers && (b.Role == "roles/storage.objectCreator" || slices.Contains(attestWriteRoles, b.Role)) {
				warns = append(warns, "the runner service account has "+b.Role+" on attestations/ (ebpf_profiles_legacy_upload): a job can create an object there first and block the attestation (reason exists)")
			}
		}
	}
	if !create {
		problems = append(problems, "the controller service account has no roles/storage.objectCreator on attestations/ (controller_attest_create): the attestation write fails (reason denied)")
	}
	return problems, warns
}
