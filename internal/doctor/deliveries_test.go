// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func dl(id int64, guid string, ago time.Duration, code int) delivery {
	return delivery{ID: id, GUID: guid, DeliveredAt: t0.Add(-ago), StatusCode: code, Event: "workflow_job"}
}

// appList is the input of summarizeDeliveries for App deliveries.
func appList(ds ...delivery) deliveryList {
	return deliveryList{All: ds, App: true}
}

func hasDetail(r provider.Result, sub string) bool {
	for _, d := range r.Details {
		if strings.Contains(d, sub) {
			return true
		}
	}
	return false
}

func TestSummarizeDeliveriesAllOK(t *testing.T) {
	r := summarizeDeliveries(appList(dl(1, "a", time.Minute, 202), dl(2, "b", 2*time.Hour, 200)), t0)
	expect(t, r, provider.Pass, "2 deliveries (2 webhooks) in 24h, 0 webhooks failed (0 in 1h), last 60s ago")
	if len(r.Details) != 0 || r.Fix != "" {
		t.Errorf("details %v fix %q", r.Details, r.Fix)
	}
}

func TestSummarizeDeliveriesRedelivered(t *testing.T) {
	// An outage: both webhooks failed, the janitor sent them again, and
	// the second delivery got 2xx. The GitHub list is newest first.
	ds := []delivery{
		dl(4, "b", 5*time.Minute, 202),
		dl(3, "a", 6*time.Minute, 202),
		dl(2, "b", 20*time.Minute, 503),
		dl(1, "a", 21*time.Minute, 0),
	}
	r := summarizeDeliveries(appList(ds...), t0)
	expect(t, r, provider.Pass, "4 deliveries (2 webhooks) in 24h, 0 webhooks failed (0 in 1h)")
	if !hasDetail(r, "INFO: 2 webhooks were delivered again") {
		t.Errorf("details %v", r.Details)
	}
	if r.Fix != "" {
		t.Errorf("fix %q", r.Fix)
	}
}

func TestSummarizeDeliveriesStillFailed(t *testing.T) {
	// "a": two failed deliveries, the newest one is in the last hour.
	// "b": failed, then delivered again with 2xx.
	ds := []delivery{
		dl(4, "a", 10*time.Minute, 502),
		dl(3, "b", 15*time.Minute, 200),
		dl(2, "b", 30*time.Minute, 500),
		dl(1, "a", 3*time.Hour, 500),
	}
	r := summarizeDeliveries(appList(ds...), t0)
	expect(t, r, provider.Fail, "4 deliveries (2 webhooks) in 24h, 1 webhooks failed (1 in 1h)")
	if !hasDetail(r, "HTTP 502: 1") || hasDetail(r, "HTTP 500") || !hasDetail(r, "INFO: 1 webhooks were delivered again") {
		t.Errorf("details %v", r.Details)
	}
	if !strings.Contains(r.Fix, "5xx") {
		t.Errorf("fix %q", r.Fix)
	}
	// The same webhook with the newest failure older than 1 h is a WARN.
	r = summarizeDeliveries(appList(dl(2, "a", 2*time.Hour, 500), dl(1, "a", 3*time.Hour, 500)), t0)
	expect(t, r, provider.Warn, "2 deliveries (1 webhooks) in 24h, 1 webhooks failed (0 in 1h)")
	if r.Fix != "see the failed deliveries in the hook settings; the App janitor redelivers them" {
		t.Errorf("fix %q", r.Fix)
	}
}

func TestSummarizeDeliveriesRefused(t *testing.T) {
	// A policy refusal (403) is not retryable: the janitor does not send
	// it again, and the fix does not say that it does.
	r := summarizeDeliveries(appList(dl(2, "b", time.Minute, 202), dl(1, "a", 2*time.Hour, 403)), t0)
	expect(t, r, provider.Warn, "2 deliveries (2 webhooks) in 24h, 1 webhooks failed (0 in 1h)")
	if !hasDetail(r, "HTTP 403: 1") || !hasDetail(r, "1 failed webhooks got a refusal (4xx); the janitor does not send them again") {
		t.Errorf("details %v", r.Details)
	}
	if strings.Contains(r.Fix, "redelivers") || !strings.Contains(r.Fix, "403: policy") {
		t.Errorf("fix %q", r.Fix)
	}
}

func TestSummarizeDeliveriesRedirect(t *testing.T) {
	// A 3xx answer is a redirect, not a refusal (4xx). GitHub does not
	// follow it, and the janitor does not send it again.
	r := summarizeDeliveries(appList(dl(2, "b", time.Minute, 202), dl(1, "a", 2*time.Hour, 301)), t0)
	expect(t, r, provider.Warn, "1 webhooks failed (0 in 1h)")
	if hasDetail(r, "refusal") || !hasDetail(r, "1 failed webhooks got a redirect (3xx)") || !hasDetail(r, "HTTP 301: 1") {
		t.Errorf("details %v", r.Details)
	}
	if strings.Contains(r.Fix, "4xx") || strings.Contains(r.Fix, "redelivers them") || !strings.Contains(r.Fix, "3xx") {
		t.Errorf("fix %q", r.Fix)
	}
}

func TestSummarizeDeliveriesJanitorWorkflowJobOnly(t *testing.T) {
	// The App janitor redelivers only workflow_job webhooks. A failed
	// workflow_run webhook is not redelivered.
	run := dl(1, "a", 2*time.Hour, 500)
	run.Event = "workflow_run"
	r := summarizeDeliveries(appList(run), t0)
	expect(t, r, provider.Warn, "1 webhooks failed (0 in 1h)")
	if strings.Contains(r.Fix, "redelivers them") || !strings.Contains(r.Fix, "only workflow_job") {
		t.Errorf("fix %q", r.Fix)
	}
	// One workflow_job and one workflow_run webhook failed.
	r = summarizeDeliveries(appList(run, dl(2, "b", 3*time.Hour, 502)), t0)
	if !strings.Contains(r.Fix, "redelivers 1 of them (workflow_job only)") {
		t.Errorf("fix %q", r.Fix)
	}
	// Repository hooks (a token credential): no App janitor.
	r = summarizeDeliveries(deliveryList{All: []delivery{dl(2, "b", 3*time.Hour, 502)}}, t0)
	if strings.Contains(r.Fix, "redelivers them") {
		t.Errorf("fix %q", r.Fix)
	}
}

func TestSummarizeDeliveriesCut(t *testing.T) {
	in := appList(dl(1, "a", time.Minute, 202))
	in.Cut = true
	in.Notes = []string{"the list stops at 1000 App deliveries: the check covers the last 3h, not 24h"}
	r := summarizeDeliveries(in, t0)
	expect(t, r, provider.Pass, "1 deliveries (1 webhooks) in less than 24h (the list is cut)")
	if !hasDetail(r, "covers the last 3h, not 24h") {
		t.Errorf("details %v", r.Details)
	}
}

func TestSummarizeDeliveriesNoGUID(t *testing.T) {
	// A delivery with no GUID is one webhook of its own.
	r := summarizeDeliveries(appList(dl(2, "", time.Minute, 200), dl(1, "", 2*time.Minute, 500)), t0)
	expect(t, r, provider.Fail, "2 deliveries (2 webhooks) in 24h, 1 webhooks failed (1 in 1h)")
}

func TestSummarizeDeliveriesFailedPing(t *testing.T) {
	// The M1 install: GitHub sent the ping before the controller saved
	// the App (HTTP 401), and the later webhooks passed. A ping carries
	// no job: no FAIL, an INFO detail.
	ping := dl(1, "p", 10*time.Minute, 401)
	ping.Event = "ping"
	r := summarizeDeliveries(appList(dl(3, "b", time.Minute, 202), dl(2, "a", 5*time.Minute, 202), ping), t0)
	expect(t, r, provider.Pass, "3 deliveries (3 webhooks) in 24h, 0 webhooks failed (0 in 1h)")
	if !hasDetail(r, "INFO: 1 ping webhooks failed") || hasDetail(r, "HTTP 401") || r.Fix != "" {
		t.Errorf("details %v fix %q", r.Details, r.Fix)
	}
	// Only the failed ping: no delivery shows that the webhooks work.
	r = summarizeDeliveries(appList(ping), t0)
	expect(t, r, provider.Warn, "1 deliveries (1 webhooks) in 24h, 0 webhooks failed (0 in 1h)")
	if !hasDetail(r, "INFO: 1 ping webhooks failed") || !strings.Contains(r.Fix, "run a job") {
		t.Errorf("details %v fix %q", r.Details, r.Fix)
	}
	// A failed job webhook next to the ping is still a FAIL.
	r = summarizeDeliveries(appList(dl(2, "a", 5*time.Minute, 401), ping), t0)
	expect(t, r, provider.Fail, "2 deliveries (2 webhooks) in 24h, 1 webhooks failed (1 in 1h)")
	if !hasDetail(r, "HTTP 401: 1") || !hasDetail(r, "INFO: 1 ping webhooks failed") {
		t.Errorf("details %v", r.Details)
	}
}
