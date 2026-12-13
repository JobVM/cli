// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// intakeEvent is one decision event line of Cloud Logging.
func intakeEvent(ago time.Duration, event, reason string) map[string]any {
	return map[string]any{"timestamp": ts(ago), "severity": "INFO", "jsonPayload": map[string]any{
		"jobvm_event": 1, "event": event, "reason": reason, "install": "jobvm"}}
}

// badPing is the event of a ping webhook with a bad signature.
func badPing(ago time.Duration) map[string]any {
	e := intakeEvent(ago, "webhook.received", "bad_signature")
	e["jsonPayload"].(map[string]any)["details"] = map[string]any{"github_event": "ping", "status": 401}
	return e
}

func queuedHooks(n int, from time.Duration) []any {
	var es []any
	for i := range n {
		es = append(es, intakeEvent(from+time.Duration(i)*time.Minute, "webhook.received", "queued"))
	}
	return es
}

func scanFinds(n int, from time.Duration) []any {
	var es []any
	for i := range n {
		es = append(es, intakeEvent(from+time.Duration(i)*time.Minute, "job.relaunch", "scan_lost_webhook"))
	}
	return es
}

func TestWebhookIntake(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []any
		status provider.Status
		reason string
		fix    string
		detail string
	}{
		{name: "no jobs", status: provider.Pass, reason: "no queued webhook and no job found by the scan in 24 h"},
		{name: "webhooks only", events: queuedHooks(20, time.Hour), status: provider.Pass,
			reason: "20 queued webhooks, 0 jobs found only by the queued-job scan in 24 h"},
		{name: "one lost webhook", events: append(queuedHooks(30, time.Hour), scanFinds(1, 3*time.Hour)...), status: provider.Pass,
			reason: "30 queued webhooks, 1 jobs found only by the queued-job scan in 24 h"},
		{name: "polling only", events: scanFinds(4, time.Hour), status: provider.Warn,
			reason: "webhooks silent: 4 jobs found only by the queued-job scan, 0 queued webhooks in 24 h", fix: "/webhook"},
		{name: "webhooks stopped", events: append(scanFinds(3, 10*time.Minute), queuedHooks(10, 5*time.Hour)...), status: provider.Warn,
			reason: "webhooks stopped: no queued webhook since " + ts(5*time.Hour) + "; 3 jobs after it came from the queued-job scan", fix: "Active"},
		{name: "many lost", events: append(queuedHooks(10, 2*time.Hour), scanFinds(3, 30*time.Hour/10)...), status: provider.Warn,
			reason: "3 of 13 new jobs (23%) came from the queued-job scan in 24 h", fix: "secret"},
		{name: "bad signatures", events: append(queuedHooks(5, time.Hour), intakeEvent(time.Minute, "webhook.received", "bad_signature")), status: provider.Warn,
			reason: "1 webhooks with a bad signature in 24 h", fix: "JOBVM_WEBHOOK_SECRET"},
		// The ping of a new App came before the controller saved the App
		// (fault 3 of the M1 record): no WARN, an INFO detail.
		{name: "bad ping", events: append(queuedHooks(5, time.Hour), badPing(2*time.Hour)), status: provider.Pass,
			reason: "5 queued webhooks, 0 jobs found only by the queued-job scan in 24 h", detail: "INFO: 1 ping webhooks with a bad signature"},
		{name: "bad ping and bad job webhook", events: append(queuedHooks(5, time.Hour), badPing(2*time.Hour),
			intakeEvent(time.Minute, "webhook.received", "bad_signature")), status: provider.Warn,
			reason: "1 webhooks with a bad signature in 24 h", fix: "JOBVM_WEBHOOK_SECRET", detail: "webhooks with a bad signature: 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := statusServer(t, 200)
			f := healthy(srv.URL)
			f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": tc.events})
			r := runCheck(t, checker(t, f, srv, nil), "gcp.webhook-intake")
			want(t, r, tc.status, tc.reason)
			if tc.reason != "" && !strings.Contains(r.Reason, tc.reason) {
				t.Errorf("reason %q, want %q", r.Reason, tc.reason)
			}
			if !strings.Contains(r.Fix, tc.fix) {
				t.Errorf("fix %q, want %q in it", r.Fix, tc.fix)
			}
			if tc.detail != "" && !strings.Contains(strings.Join(r.Details, "\n"), tc.detail) {
				t.Errorf("details %v, want %q in them", r.Details, tc.detail)
			}
			if tc.status == provider.Warn && !strings.Contains(r.Fix, "jobvm doctor --stage github") {
				t.Errorf("fix %q: no pointer to the github stage", r.Fix)
			}
		})
	}
}
