// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.webhook-intake: do the workflow_job webhooks still arrive, or does
// only the scan of queued jobs find the jobs (awesome-runners-2026-11.md,
// rank 5; zoomies: "a fleet that silently stopped receiving webhooks
// looks exactly like a quiet fleet").
//
// The controller writes the event webhook.received (reason queued or
// duplicate) for each "queued" webhook of this install. The scan of
// queued jobs (server/queuedscan.go) writes job.relaunch with the reason
// scan_lost_webhook for each queued job that had no webhook. The check
// counts the two in the last 24 h. It reads Cloud Logging only.

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

const (
	// intakeWindow is the time that the check reads.
	intakeWindow = 24 * time.Hour
	// intakeMaxLines limits the log lines that the check reads.
	intakeMaxLines = 5000
	// intakeLostShare: a larger share of the new jobs from the scan gives WARN.
	intakeLostShare = 0.10
	// intakeStoppedMin: this many scan finds after the newest queued
	// webhook give WARN "webhooks stopped".
	intakeStoppedMin = 2
)

// intakeFilter selects the queued webhooks, the webhooks with a bad
// signature and the scan finds of an install since a time.
func intakeFilter(o Origin, install string, since time.Time) string {
	return EventFilter(o, install, since, "") + fmt.Sprintf(
		` AND ((jsonPayload.event=%q AND jsonPayload.reason=(%q OR %q OR %q)) OR (jsonPayload.event=%q AND jsonPayload.reason=%q))`,
		events.WebhookReceived, events.Queued, events.Duplicate, events.BadSignature, events.JobRelaunch, events.ScanLostWebhook)
}

func (c *Checker) webhookIntake(ctx context.Context) provider.Result {
	now := c.now()
	since := now.Add(-intakeWindow)
	install := c.F.Get("JOBVM_INSTALL", c.F.Name)
	es, err := ReadLogs(ctx, c.API, c.F.Project, intakeFilter(c.origin(ctx), install, since), intakeMaxLines)
	if err != nil {
		return c.apiErr("read events from Cloud Logging", err)
	}
	var hooks, scans, badSig, badPings, scansAfter int
	var lastHook time.Time
	var recs []events.Record
	for _, e := range es {
		r, ok := events.FromFields(e.Timestamp, e.JSONPayload)
		if !ok || r.Time.Before(since) {
			continue
		}
		recs = append(recs, r)
		switch {
		case r.Event == string(events.WebhookReceived) && (r.Reason == string(events.Queued) || r.Reason == string(events.Duplicate)):
			hooks++
			if r.Time.After(lastHook) {
				lastHook = r.Time
			}
		case r.Event == string(events.WebhookReceived) && r.Reason == string(events.BadSignature) && r.Details["github_event"] == "ping":
			// A ping carries no job. GitHub sends it when the owner
			// creates the App, often before the controller saved the
			// App and its secret (fault 3 of the M1 record in
			// the end-to-end test results). The event name is not signed, but
			// a real secret mismatch also gives bad signatures for the
			// job webhooks, and the check counts those.
			badPings++
		case r.Event == string(events.WebhookReceived) && r.Reason == string(events.BadSignature):
			badSig++
		case r.Event == string(events.JobRelaunch) && r.Reason == string(events.ScanLostWebhook):
			scans++
		}
	}
	for _, r := range recs {
		if r.Event == string(events.JobRelaunch) && r.Time.After(lastHook) {
			scansAfter++
		}
	}
	url := c.F.ControllerURL()
	if url == "" {
		url = "https://CONTROLLER"
	}
	fix := "check the webhook of the GitHub App (or of the repository in token mode): the URL is " + url + "/webhook, " +
		"\"Active\" is on, the event \"Workflow jobs\" is on, and the secret equals the secret JOBVM_WEBHOOK_SECRET of the controller; " +
		"then read \"Recent Deliveries\" of the App; run `jobvm doctor --stage github --repo OWNER/REPO` (checks gh.webhook and gh.deliveries)"
	details := []string{
		fmt.Sprintf("queued webhooks: %d; jobs found only by the scan: %d; webhooks with a bad signature: %d", hooks, scans, badSig),
		docsurl.Links("the scan runs only with the reconciler (JOBVM_STATE_BUCKET) and reads at most the 10 newest repositories (docs/events.md)"),
	}
	if badPings > 0 {
		details = append(details, fmt.Sprintf("INFO: %d ping webhooks with a bad signature; a ping carries no job, and the check does not count it "+
			"(GitHub sends the ping when the App is made, often before the controller saved the App and its webhook secret)", badPings))
	}
	if !lastHook.IsZero() {
		details = append(details, "newest queued webhook: "+lastHook.UTC().Format(time.RFC3339))
	}
	if len(es) >= intakeMaxLines {
		details = append(details, fmt.Sprintf("the check read only the newest %d lines", intakeMaxLines))
	}
	var res provider.Result
	switch {
	case scans > 0 && hooks == 0:
		res = warn(fix, "webhooks silent: %d jobs found only by the queued-job scan, 0 queued webhooks in 24 h", scans)
	case hooks > 0 && scansAfter >= intakeStoppedMin:
		res = warn(fix, "webhooks stopped: no queued webhook since %s; %d jobs after it came from the queued-job scan",
			lastHook.UTC().Format(time.RFC3339), scansAfter)
	case scans > 0 && float64(scans)/float64(scans+hooks) >= intakeLostShare:
		res = warn(fix, "%d of %d new jobs (%d%%) came from the queued-job scan in 24 h: GitHub did not deliver their webhooks",
			scans, scans+hooks, scans*100/(scans+hooks))
	case badSig > 0:
		res = warn("set the same secret in the GitHub App webhook and in the controller secret JOBVM_WEBHOOK_SECRET; "+
			"then run `jobvm doctor --stage github --repo OWNER/REPO`", "%d webhooks with a bad signature in 24 h", badSig)
	case hooks == 0:
		res = pass("no queued webhook and no job found by the scan in 24 h (a quiet fleet, or no jobs)")
	default:
		res = pass("%d queued webhooks, %d jobs found only by the queued-job scan in 24 h", hooks, scans)
	}
	if badSig > 0 && res.Status == provider.Warn && res.Fix == fix {
		res.Fix += fmt.Sprintf("; %d webhooks had a bad signature: the secrets differ", badSig)
	}
	res.Details = details
	return res
}
