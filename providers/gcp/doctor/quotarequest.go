// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// Quota guidance and quota requests. The doctor only prints the plan and
// the commands. Only SendQuotaRequest writes: the CLI calls it after the
// user agrees ("jobvm quota request"). See docs/quotas.md.

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// QuotaRequest is one planned quota preference (an increase request).
type QuotaRequest struct {
	Key           QuotaKey
	Unit          string
	PrefID        string // the ID of the existing preference, or a new ID
	Existing      bool   // a preference for this quota exists; the request updates it
	Current       float64
	Value         float64
	Justification string
}

// Requests returns the requests for the quotas that are below the need.
// It never plans a change of a pending request.
func (r *QuotaReport) Requests() []QuotaRequest {
	var out []QuotaRequest
	for _, l := range r.Lines {
		if l.Ask <= 0 || l.Ask <= l.Limit {
			continue
		}
		if l.Pref != nil && l.Pref.State() == "pending" {
			continue
		}
		q := QuotaRequest{Key: l.Key, Unit: l.Unit, Current: l.Limit, Value: l.Ask, PrefID: newPrefID(l.Key)}
		if l.Pref != nil {
			q.PrefID, q.Existing = l.Pref.ID, true
		}
		where := "in " + l.Key.Region
		if l.Key.Region == "" {
			where = "in all regions"
		}
		q.Justification = fmt.Sprintf("JobVM self-hosted CI runners (one VM per job) %s: the planned peak of %d concurrent jobs needs %s %s.",
			where, r.Need.Config.PeakJobs, num(l.Ask), l.Unit)
		out = append(out, q)
	}
	return out
}

var notID = regexp.MustCompile(`[^a-z0-9-]+`)

// newPrefID makes a preference ID: jobvm-n2d-cpus-us-central1.
func newPrefID(k QuotaKey) string {
	id := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(k.ID), "-per-project-region"), "-per-project-zone"), "-per-project")
	s := "jobvm-" + id
	if k.DimValue != "" {
		s += "-" + strings.ToLower(k.DimValue)
	}
	if k.Region != "" {
		s += "-" + k.Region
	}
	s = strings.Trim(notID.ReplaceAllString(s, "-"), "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	return s
}

// EmailPlaceholder is the text that the user replaces in a printed command.
const EmailPlaceholder = "YOUR_EMAIL"

// Command returns the gcloud command that sends the request. The e-mail
// is a placeholder unless email is given (the CLI user's own address).
func (q QuotaRequest) Command(project, email string) string {
	if email == "" {
		email = EmailPlaceholder
	}
	var b strings.Builder
	if q.Existing {
		fmt.Fprintf(&b, "gcloud quotas preferences update %s", q.PrefID)
	} else {
		b.WriteString("gcloud quotas preferences create")
	}
	fmt.Fprintf(&b, " --project=%s --service=%s --quota-id=%s --preferred-value=%s", project, computeService, q.Key.ID, num(q.Value))
	if d := q.Key.DimsFlag(); d != "" {
		fmt.Fprintf(&b, " --dimensions=%s", d)
	}
	if !q.Existing {
		fmt.Fprintf(&b, " --preference-id=%s", q.PrefID)
	}
	fmt.Fprintf(&b, " --justification=%q --email=%s", q.Justification, email)
	return b.String()
}

// QuotaConsoleURL is the Quotas page of the Google Cloud console for the
// project. Filter it by the quota ID or the metric name.
func QuotaConsoleURL(project string) string {
	return "https://console.cloud.google.com/iam-admin/quotas?project=" + url.QueryEscape(project)
}

// Patcher is an API that can send PATCH requests. Only the quota request
// uses it.
type Patcher interface {
	Patch(ctx context.Context, url string, in, out any) error
}

// QuotaRequestCall returns the Cloud Quotas API call of a request:
// quotaPreferences.patch with allowMissing=true. email may be empty.
func QuotaRequestCall(project string, q QuotaRequest, email string, validateOnly bool) (string, map[string]any) {
	body := map[string]any{
		"service":       computeService,
		"quotaId":       q.Key.ID,
		"quotaConfig":   map[string]any{"preferredValue": num(q.Value)},
		"justification": q.Justification,
	}
	if d := q.Key.Dims(); len(d) > 0 {
		body["dimensions"] = d
	}
	mask := "quotaConfig.preferredValue,justification"
	if email != "" {
		body["contactEmail"] = email
		mask += ",contactEmail"
	}
	v := url.Values{"allowMissing": {"true"}, "updateMask": {mask}}
	if validateOnly {
		v.Set("validateOnly", "true")
	}
	return fmt.Sprintf("%sprojects/%s/locations/global/quotaPreferences/%s?%s", quotasAPI, project, url.PathEscape(q.PrefID), v.Encode()), body
}

// SendQuotaRequest creates or updates the quota preference with
// quotaPreferences.patch and allowMissing=true. With validateOnly, Google
// checks the request and changes nothing. email may be empty.
func SendQuotaRequest(ctx context.Context, api Patcher, project string, q QuotaRequest, email string, validateOnly bool) error {
	u, body := QuotaRequestCall(project, q, email, validateOnly)
	return api.Patch(ctx, u, body, nil)
}
