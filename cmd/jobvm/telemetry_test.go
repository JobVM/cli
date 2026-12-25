// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/license"
	"github.com/jobvm/cli/internal/vendortel"
	"github.com/jobvm/cli/provider"
)

func TestTelemetryShowAndHistory(t *testing.T) {
	st := &provider.MemState{}
	fakeUsageTarget(t, st, 0)
	ctx := context.Background()
	var out bytes.Buffer
	// Before the first controller tick.
	if code, _ := run(ctx, []string{"telemetry", "show", "--project", "proj-p1"}, &out); code != 1 ||
		!strings.Contains(out.String(), "did not write its state yet") {
		t.Fatalf("show before the first tick: %d\n%s", code, out.String())
	}
	const install = "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	if err := st.Put(ctx, license.StateKey("production"), []byte(`{"install_id":"`+install+`"}`), ""); err != nil {
		t.Fatal(err)
	}
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		b.ReadFrom(r.Body)
		bodies = append(bodies, b.String())
		w.WriteHeader(204)
	}))
	defer srv.Close()
	now := time.Now().UTC()
	agg := &vendortel.Aggregator{Now: func() time.Time { return now }}
	agg.Observe(events.Event{Name: events.RunnerStarted, Reason: events.RuntimeVM, Repo: "acme/secret"})
	agg.Observe(events.Event{Name: events.LaunchDone, Reason: events.RuntimeVM, MachineType: "e2-standard-2", Spot: "true", Duration: 20 * time.Second})
	m := &vendortel.Manager{Store: st, Env: "production", Agg: agg, Client: &vendortel.Client{URL: srv.URL},
		Facts:    vendortel.Facts{Provider: "gcp", RegionCount: 1, Version: "0.4.1", On: true},
		Identity: cliIdentity(st, "production"), Now: func() time.Time { return now },
		Jitter: func(d time.Duration) time.Duration { return d / 2 }}
	m.Tick(ctx)
	out.Reset()
	if code, err := run(ctx, []string{"telemetry", "show", "--project", "proj-p1"}, &out); code != 0 || err != nil {
		t.Fatalf("show: %d %v\n%s", code, err, out.String())
	}
	s := out.String()
	for _, want := range []string{"vendor telemetry: on", "next send:", `"install_id": "` + install + `"`, `"runner.started": {`, `"e2": {`,
		`"family_sizes": {`, `"2": {`, `"capacity": {`, "schema v1.3 (family_sizes, capacity)"} {
		if !strings.Contains(s, want) {
			t.Errorf("show has no %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "acme") {
		t.Errorf("show has a repository name:\n%s", s)
	}
	// Send it (the next day) and read the history.
	now = now.Truncate(24 * time.Hour).Add(37 * time.Hour) // after 12:00 of the next day
	m.Tick(ctx)
	if len(bodies) != 1 {
		t.Fatalf("sends %d", len(bodies))
	}
	out.Reset()
	if code, err := run(ctx, []string{"telemetry", "history", "--project", "proj-p1", "--json"}, &out); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	var h []vendortel.Record
	var compact bytes.Buffer
	if err := json.Unmarshal(out.Bytes(), &h); err != nil || len(h) != 1 || json.Compact(&compact, h[0].Payload) != nil || compact.String() != bodies[0] ||
		!strings.Contains(bodies[0], `"jobs_day":1`) {
		t.Fatalf("history %s %v", out.String(), err)
	}
	out.Reset()
	if code, err := run(ctx, []string{"telemetry", "show", "--project", "proj-p1"}, &out); err != nil || !strings.Contains(out.String(), "last send: "+vendortel.MinuteText(now)+", sent") || !strings.Contains(out.String(), "  Jobs: 1 on the day") {
		t.Errorf("show after a send: %d %v\n%s", code, err, out.String())
	}
	out.Reset()
	if _, err := run(ctx, []string{"telemetry", "show", "--project", "proj-p1", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var x telemetryNext
	if err := json.Unmarshal(out.Bytes(), &x); err != nil || !x.On || x.Last == nil || !x.Last.SentAt.Equal(now) || x.NextSend.IsZero() || !json.Valid(x.Payload) {
		t.Errorf("show --json: %v\n%s", err, out.String())
	}
	if code, _ := run(ctx, []string{"telemetry", "bad"}, &out); code != 2 {
		t.Error("an unknown command")
	}
}
