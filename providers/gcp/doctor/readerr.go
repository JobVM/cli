// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The result of a check whose read failed. A refused read (HTTP 403) proves
// nothing about the install, so it is SKIP: a short reason, the answer of
// Google in the details, and a fix. The fix is not the same in the CLI
// (the account of the user can get the permission) and in the controller
// (its account has few rights, and that is correct).

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// thisCheck stands for the ID of the check in a fix text. Checks puts the
// ID there (fillID).
const thisCheck = "THIS_CHECK"

// runThis is the command that runs this one check with the account of the
// user. The console adds --project, --region and --name (clicmd).
const runThis = "jobvm doctor --only " + thisCheck

// fillID puts the ID of the check in its fix text. A run without --stage
// has no preflight checks.
func fillID(ch provider.Check) provider.Check {
	run := ch.Run
	ch.Run = func(ctx context.Context) provider.Result {
		r := run(ctx)
		if strings.HasPrefix(ch.ID, "pre.") {
			r.Fix = strings.ReplaceAll(r.Fix, runThis, "jobvm doctor --stage preflight --only "+thisCheck)
		}
		r.Fix = strings.ReplaceAll(r.Fix, thisCheck, ch.ID)
		return r
	}
	return ch
}

// fixRead is the fix for a detail that was not read for another reason than
// a missing permission.
const fixRead = "Google did not answer as expected: wait some minutes, then run " + runThis

// apiErr turns an API error into a result: SKIP on 403, FAIL otherwise.
func (c *Checker) apiErr(what string, err error) provider.Result {
	return readErr(c.Self, c.F.Project, what, err)
}

// stateErr is apiErr for an object of the state bucket. The controller
// writes these objects, so a permission that its account does not have is
// a fault of the install (WARN). For another account it proves nothing.
func (c *Checker) stateErr(what string, err error) provider.Result {
	r := c.apiErr(what, err)
	if c.selfDenied(err) {
		r.Status = provider.Warn
		r.Reason = "the controller may not read its own state: the " + what + missing(err)
		r.Headline, r.Impact = "The controller has no permission to read its own state", core.ImpactUnknown
		r.Fix = "run terraform apply: it gives the controller the right to use the state/ objects of the bucket " + c.F.Get("JOBVM_STATE_BUCKET", "")
	}
	return r
}

// missing names the permission of a refused read: " (missing permission
// P)", or "".
func missing(err error) string {
	if p := permissionOf(err); p != "" {
		return " (missing permission " + p + ")"
	}
	return ""
}

func permissionOf(err error) string {
	var he *HTTPError
	if !errors.As(err, &he) {
		return ""
	}
	if he.Permission != "" {
		return he.Permission
	}
	return deniedPermission(he.Msg)
}

// normalForController tells that Terraform does not give the permission to
// the controller: the metadata of a bucket, and the IAM policies.
func normalForController(perm string) bool {
	return perm == "storage.buckets.get" || strings.HasSuffix(perm, ".getIamPolicy")
}

// isRateLimit tells if a 403 is about a rate limit and not about a right.
func isRateLimit(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "rate limit") || strings.Contains(m, "ratelimit") || strings.Contains(m, "quota exceeded")
}

var apiHostRE = regexp.MustCompile(`\b[a-z]+\.googleapis\.com\b`)

// readWhat is what without its verb: "get cache bucket" is "cache bucket".
func readWhat(what string) string {
	for _, verb := range []string{"get ", "list ", "read ", "the "} {
		what = strings.TrimPrefix(what, verb)
	}
	return what
}

// readErr is the result of a failed read of what. self: the caller is the
// controller.
func readErr(self bool, project, what string, err error) provider.Result {
	if !IsDenied(err) {
		fix := docsurl.Links("run gcloud auth application-default login; check the roles of the account (docs/ai/gcp.md); then run jobvm doctor again")
		if self {
			fix = "wait some minutes, then run the checks again. If the error stays, run the check with your own account: " + runThis
		}
		r := fail(fix, "%s: %v", what, err)
		r.Headline, r.Impact = "Cannot read the "+readWhat(what), core.ImpactUnknown
		return r
	}
	what = readWhat(what)
	r := skip("not checked: no permission to read the %s%s", what, missing(err))
	r.Details = []string{r.ReadErrors.Line("answer of Google: " + err.Error())}
	perm := permissionOf(err)
	switch {
	case apiOff(err):
		api := apiHostRE.FindString(err.Error())
		if api == "" {
			api = "API"
		}
		r.Reason = "not checked: cannot read the " + what + ", because an API is off in the project"
		r.Fix = fmt.Sprintf("gcloud services enable %s --project %s; wait 1 minute, then run %s", api, project, runThis)
	case isRateLimit(err):
		r.Reason = "not checked: Google refused the read of the " + what + " because of a rate limit"
		r.Fix = "wait 1 minute, then run " + runThis
	case self && normalForController(perm):
		r.Fix = "This is normal: the account of the controller does not have this permission, and it does not need it. Run the check with your own account: " + runThis
	case self:
		r.Fix = "This is no proof of a fault: the account of the controller has few rights. Run the check with your own account: " + runThis
	case perm == "serviceusage.services.use":
		r.Fix = "give your account roles/serviceusage.serviceUsageConsumer on project " + project + ", then run " + runThis
	case perm != "":
		r.Fix = "give your account a role with the permission " + perm + " on project " + project + ", then run " + runThis
	default:
		r.Fix = "give your account the right to read (for example roles/viewer) on project " + project + ", then run " + runThis
	}
	return r
}
