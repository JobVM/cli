// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/projectrecords"
	"github.com/jobvm/cli/provider"
)

// withRecordsRoles adds the read roles of project_records to the
// controller account of the healthy fake.
func withRecordsRoles(f *fakeAPI, roles ...string) {
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/compute.instanceAdmin.v1", "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": "roles/cloudtasks.enqueuer", "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": "roles/logging.logWriter", "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": roles[0], "members": []string{"serviceAccount:" + ctlSA}},
		map[string]any{"role": roles[len(roles)-1], "members": []string{"serviceAccount:" + ctlSA}},
	}})
}

func TestProjectRecordsCheck(t *testing.T) {
	// No env: skip. Off: pass.
	_, c := poolChecker(t)
	if r := c.projectRecords(context.Background()); r.Status != provider.Skip {
		t.Errorf("no env: %+v", r)
	}
	_, c = poolChecker(t, envKV("JOBVM_PROJECT_RECORDS", "false"))
	if r := c.projectRecords(context.Background()); r.Status != provider.Pass || !strings.Contains(r.Reason, "off") {
		t.Errorf("off: %+v", r)
	}
	// A missing role: warn with the fix.
	_, c = poolChecker(t, envKV("JOBVM_PROJECT_RECORDS", "true"), envKV("JOBVM_STATE_BUCKET", "ab"))
	if r := c.projectRecords(context.Background()); r.Status != provider.Warn || !strings.Contains(r.Reason, "roles/monitoring.viewer, roles/recommender.iamViewer") ||
		!strings.Contains(r.Fix, "project_records = true") {
		t.Errorf("no roles: %+v", r)
	}
	// The roles, no read yet.
	f, c := poolChecker(t, envKV("JOBVM_PROJECT_RECORDS", "true"), envKV("JOBVM_STATE_BUCKET", "ab"))
	withRecordsRoles(f, "roles/monitoring.viewer", "roles/recommender.iamViewer")
	if r := c.projectRecords(context.Background()); r.Status != provider.Warn || !strings.Contains(r.Reason, "no read") {
		t.Errorf("no state: %+v", r)
	}
	// A fresh read: pass, with the read cost and the 90-day note.
	snap := projectrecords.Snapshot{Updated: now.Add(-20 * time.Minute), WindowEnd: now.Add(-30 * time.Minute), Status: "ok", Calls: 11, Series: 240,
		VMs: 3, Gateways: 1, SeriesDay: 5000, IAMUpdated: now.Add(-time.Hour), IAMStatus: "ok", IAMMembers: 1}
	f.set("GET", stateURL(projectrecords.StateKey), snap)
	r := c.projectRecords(context.Background())
	if r.Status != provider.Pass || !strings.Contains(r.Reason, "3 VMs with records, 1 gateways") {
		t.Errorf("fresh: %+v", r)
	}
	all := strings.Join(r.Details, "\n")
	for _, s := range []string{"about 150000 a month", "0.50 USD for each million", "90 days", "Security Command Center"} {
		if !strings.Contains(all, s) {
			t.Errorf("details: no %q in %s", s, all)
		}
	}
	// A denied recommendation read: warn.
	snap.IAMStatus, snap.IAMError = "denied", "Recommender API has not been used in project p1 before or it is disabled"
	f.set("GET", stateURL(projectrecords.StateKey), snap)
	if r := c.projectRecords(context.Background()); r.Status != provider.Warn || !strings.Contains(r.Reason, "IAM recommender") {
		t.Errorf("iam denied: %+v", r)
	}
	// A read of only a part: warn.
	snap.IAMStatus, snap.IAMError = "incomplete", "more than 20 pages"
	f.set("GET", stateURL(projectrecords.StateKey), snap)
	if r := c.projectRecords(context.Background()); r.Status != provider.Warn || !strings.Contains(r.Reason, "only a part of the recommendations") {
		t.Errorf("iam incomplete: %+v", r)
	}
	snap.Status, snap.Error = "incomplete", "more than 20 pages"
	f.set("GET", stateURL(projectrecords.StateKey), snap)
	if r := c.projectRecords(context.Background()); r.Status != provider.Warn || !strings.Contains(r.Reason, "only a part of the records") {
		t.Errorf("incomplete: %+v", r)
	}
	snap.Status, snap.Error = "ok", ""
	// An old read: warn.
	snap.IAMStatus, snap.Updated = "ok", now.Add(-5*time.Hour)
	f.set("GET", stateURL(projectrecords.StateKey), snap)
	if r := c.projectRecords(context.Background()); r.Status != provider.Warn || !strings.Contains(r.Reason, "old") {
		t.Errorf("old: %+v", r)
	}
}

func TestPaidLogsCheck(t *testing.T) {
	f, c := poolChecker(t)
	// The healthy fake has no audit config, no subnet log config, and no
	// DNS answer (404): the DNS logs are "not checked".
	r := c.paidLogs(context.Background())
	if r.Status != provider.Pass || !strings.Contains(r.Reason, "are off") {
		t.Errorf("off: %+v", r)
	}
	all := strings.Join(r.Details, "\n")
	for _, s := range []string{"Cloud DNS query logs: not checked", "0.50 USD/GiB after the first 50 GiB", "0.25 USD/GiB", "stackdriver/pricing", "network-pricing"} {
		if !strings.Contains(all, s) {
			t.Errorf("details: no %q in %s", s, all)
		}
	}
	// All three on: still a pass (the choice of the customer), with names.
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"auditConfigs": []any{
		map[string]any{"service": "allServices", "auditLogConfigs": []any{map[string]any{"logType": "ADMIN_READ"}, map[string]any{"logType": "DATA_READ"}}}}})
	f.set("GET", computeAPI+sub, map[string]any{"name": "jobvm-runners", "logConfig": map[string]any{"enable": true}})
	f.set("GET", dnsAPI+"projects/p1/policies", map[string]any{"policies": []any{map[string]any{"name": "jobvm-dns", "enableLogging": true}}})
	c.memos = nil
	r = c.paidLogs(context.Background())
	for _, s := range []string{"Data Access audit logs (allServices)", "VPC Flow Logs (the runner subnet)", "Cloud DNS query logs (policy jobvm-dns)"} {
		if r.Status != provider.Pass || !strings.Contains(r.Reason, s) {
			t.Errorf("on: no %q in %+v", s, r)
		}
	}
	found := 0
	for _, ch := range c.Checks() {
		if ch.ID == "gcp.project-records" || ch.ID == "gcp.paid-logs" {
			found++
		}
	}
	if found != 2 {
		t.Errorf("checks in the list: %d", found)
	}
}
