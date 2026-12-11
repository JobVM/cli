// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package workerpoolwire

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// The controller writes the heartbeats and the offers, and the CLI doctor
// reads them. The keys and the JSON names are the stored form, so they
// must not change.
func TestStoredForm(t *testing.T) {
	if k := OffersKey("", "p1"); k != "workerpools/production/p1/offers" {
		t.Errorf("offers key %q", k)
	}
	if k := HeartbeatKey("dev", "p1"); k != "workerpools/dev/p1/heartbeat" {
		t.Errorf("heartbeat key %q", k)
	}
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	b, err := json.Marshal(HeartbeatRecord{Heartbeat: Heartbeat{Worker: "h1", SlotsFree: 1, Slots: 2, Healthy: true}, At: at})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"worker":"h1","slots_free":1,"slots":2,"healthy":true,"at":"2026-11-27T10:00:00Z"}`
	if string(b) != want {
		t.Errorf("heartbeat JSON\n got %s\nwant %s", b, want)
	}
}

func TestReadStatus(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	cfg, err := Parse(`[{"name":"p1","token_sha256":"` + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" + `"}]`)
	if err != nil {
		t.Fatal(err)
	}
	st := &provider.MemState{}
	hb, _ := json.Marshal(map[string]HeartbeatRecord{"h1": {Heartbeat: Heartbeat{Worker: "h1", SlotsFree: 3, Slots: 4, Healthy: true}, At: now.Add(-10 * time.Second)}})
	if err := st.Put(ctx, HeartbeatKey("", "p1"), hb, ""); err != nil {
		t.Fatal(err)
	}
	of, _ := EncodeOffers([]Offer{{ID: "o1", Pool: "p1", State: OfferOpen}, {ID: "o2", Pool: "p1", State: OfferStarted}})
	if err := st.Put(ctx, OffersKey("", "p1"), of, ""); err != nil {
		t.Fatal(err)
	}
	got, err := ReadStatus(ctx, st, "", cfg, now)
	if err != nil || len(got) != 1 {
		t.Fatalf("status %v err %v", got, err)
	}
	s := got[0]
	if s.Workers != 1 || s.HealthyWorkers != 1 || s.FreeSlots != 2 || s.OpenOffers != 1 || s.StartedOffers != 1 {
		t.Errorf("status %+v", s)
	}
}
