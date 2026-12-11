// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/capadvice"
	"github.com/jobvm/cli/provider"
)

func adviceJSON(t *testing.T, s capadvice.Snapshot) map[string]any {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCapacityAdviceCheck(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_CAPACITY_ADVICE", "true"))
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return now }

	// No cache yet.
	want(t, runCheck(t, c, "gcp.capacity-advice"), provider.Warn, "no capacity advice cache yet")

	read := now.Add(-3 * time.Minute)
	snap := capadvice.Snapshot{Updated: read, Status: "ok", Calls: 2, Interval: "10m0s", Entries: []capadvice.Entry{
		{Region: "us-central1", Zone: "us-central1-a", MachineType: "t2a-standard-2", State: capadvice.Scored, Score: 0.5, UptimeSec: 60, VMs: 3, Read: read},
		{Region: "us-central1", Zone: "us-central1-c", MachineType: "t2a-standard-2", State: capadvice.Absent, Read: read},
		{Region: "us-east1", Zone: "us-east1-b", MachineType: "t2a-standard-2", State: capadvice.NotOffered, Read: read},
	}}
	f.set("GET", stateURL(capadvice.StateKey), adviceJSON(t, snap))
	r := runCheck(t, c, "gcp.capacity-advice")
	want(t, r, provider.Pass, "refreshed 3m0s ago (interval 10m0s), 2 calls, 3 zone entries")
	want(t, r, provider.Pass, "us-central1 t2a-standard-2: score 0.50, uptime 1m0s, read 3m0s ago; zones us-central1-a(3) us-central1-c(0)")
	want(t, r, provider.Pass, "us-east1-b(not offered)")

	// Denied: a warning with the role, never a failure.
	snap.Status, snap.Error = "denied", "capacity advice: permission denied: HTTP 403: Required 'compute.advice.capacity' permission"
	f.set("GET", stateURL(capadvice.StateKey), adviceJSON(t, snap))
	r = runCheck(t, c, "gcp.capacity-advice")
	want(t, r, provider.Warn, "missing permission compute.advice.capacity")
	if !strings.Contains(r.Fix, "roles/compute.viewer") {
		t.Errorf("fix %q", r.Fix)
	}

	// An old cache.
	snap.Status, snap.Error, snap.Updated = "ok", "", now.Add(-2*time.Hour)
	f.set("GET", stateURL(capadvice.StateKey), adviceJSON(t, snap))
	want(t, runCheck(t, c, "gcp.capacity-advice"), provider.Warn, "2h0m0s old")

	// A read error of the state is a warning too.
	f.set("GET", stateURL(capadvice.StateKey), &HTTPError{Code: 500, Msg: "boom"})
	want(t, runCheck(t, c, "gcp.capacity-advice"), provider.Warn, "boom")
}

func TestCapacityAdviceCheckOff(t *testing.T) {
	_, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_CAPACITY_ADVICE", "false"))
	want(t, runCheck(t, c, "gcp.capacity-advice"), provider.Skip, "off")
	_, c = poolChecker(t, envKV("JOBVM_CAPACITY_ADVICE", "true"))
	want(t, runCheck(t, c, "gcp.capacity-advice"), provider.Warn, "no JOBVM_STATE_BUCKET")
}
