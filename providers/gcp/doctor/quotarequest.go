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
	"time"

	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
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
	out, _ := r.requests()
	return out
}

// Present returns the live limits of the report and the stored limits.
func (r *QuotaReport) Present(fc quotaforecast.Snapshot, view quotawire.Snapshot, now time.Time) *PresentLimits {
	p := NewPresentLimits(r.Prefs, r.PrefErr, fc, view, now)
	for _, l := range r.Lines {
		if l.HasLimit {
			p.AddLive(l.Key, l.Limit)
		}
	}
	if r.HasGPULimit {
		p.AddLive(QuotaKey{ID: "GPUS-ALL-REGIONS-per-project"}, r.GPUsAllRegions)
	}
	return p
}

// requests returns the requests to send, and a note for each quota that is
// below the need and has no request (PresentLimits.Decide).
func (r *QuotaReport) requests() (out []QuotaRequest, notes []string) {
	present := r.Present(quotaforecast.Snapshot{}, quotawire.Snapshot{}, time.Time{})
	for _, q := range raise(r.planned(), r.seen) {
		switch d := present.Decide(q); {
		case d.Print:
			out = append(out, d.Request)
		case d.Pending == "": // the details have a line for each request
			notes = append(notes, d.Note)
		}
	}
	return out, notes
}

// peakRequest is the request that makes a quota large enough for the peak.
func peakRequest(l QuotaLine, peak int) QuotaRequest {
	where := "in " + l.Key.Region
	if l.Key.Region == "" {
		where = "in all regions"
	}
	return QuotaRequest{Key: l.Key, Unit: l.Unit, Current: l.Limit, Value: l.Ask, PrefID: newPrefID(l.Key),
		Justification: fmt.Sprintf("JobVM self-hosted CI runners (one VM per job) %s: the planned peak of %d concurrent jobs needs %s %s.",
			where, peak, num(l.Ask), l.Unit)}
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
