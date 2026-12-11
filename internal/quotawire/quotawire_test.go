// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quotawire

import (
	"encoding/json"
	"testing"
	"time"
)

// The launcher writes the snapshot and the CLI doctor reads it. The key
// and the JSON names are the stored form, so they must not change.
func TestSnapshotJSONNames(t *testing.T) {
	if k := StateKey("production"); k != "quota/production/view" {
		t.Errorf("key %q", k)
	}
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	s := Snapshot{Read: at, Skips: map[string]*Skip{SkipKey("us-central1", "C4D_CPUS"): {Region: "us-central1", Metric: "C4D_CPUS",
		Limit: 24, PerVM: 4, Count: 3, First: at, Last: at, Names: map[string]SkipName{"vm-1": {Need: 4, At: at}}}}}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"read":"2026-11-27T10:00:00Z","skips":{"us-central1/C4D_CPUS":{"region":"us-central1","metric":"C4D_CPUS",` +
		`"limit":24,"per_vm":4,"count":3,"first":"2026-11-27T10:00:00Z","last":"2026-11-27T10:00:00Z",` +
		`"names":{"vm-1":{"need":4,"at":"2026-11-27T10:00:00Z"}}}}}`
	if string(b) != want {
		t.Errorf("JSON\n got %s\nwant %s", b, want)
	}
	hs := Hints(s, at.Add(time.Minute))
	if len(hs) != 1 || hs[0].Fits != 6 || hs[0].Ask != 28 || hs[0].Name() != "C4D" || hs[0].Unit() != "vCPU" {
		t.Errorf("hints %+v", hs)
	}
}
