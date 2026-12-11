// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package capadvice

import (
	"encoding/json"
	"testing"
	"time"
)

// The launcher writes the snapshot and the CLI doctor reads it. The JSON
// names are the stored form, so they must not change.
func TestSnapshotJSONNames(t *testing.T) {
	read := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	s := Snapshot{Updated: read, Status: "ok", Calls: 1, Interval: "10m0s", Entries: []Entry{{
		Region: "us-central1", Zone: "us-central1-a", MachineType: "n2d-standard-2", Family: "n2d",
		State: Scored, Score: 0.5, Obtainability: 0.6, UptimeSec: 60, VMs: 2, Read: read,
	}}}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"updated":"2026-11-27T10:00:00Z","status":"ok","calls":1,"interval":"10m0s","entries":[` +
		`{"region":"us-central1","zone":"us-central1-a","machine_type":"n2d-standard-2","family":"n2d","state":"scored",` +
		`"score":0.5,"obtainability":0.6,"uptime_s":60,"vms":2,"read":"2026-11-27T10:00:00Z"}]}`
	if string(b) != want {
		t.Errorf("JSON\n got %s\nwant %s", b, want)
	}
	if StateKey != "capacity-advice" || DefaultInterval != 10*time.Minute {
		t.Errorf("key %q interval %s", StateKey, DefaultInterval)
	}
}
