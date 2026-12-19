// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package workerpoolwire

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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

const testHashA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const testHashB = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

func TestPoolConfigHelpersAndAllowsRepo(t *testing.T) {
	def := PoolConfig{}
	if def.ClaimWait() != DefaultClaimTimeout || def.LeaseTime() != DefaultLease ||
		def.HeartbeatMax() != DefaultHeartbeatTimeout || def.Overflow() != 0 {
		t.Errorf("default durations: claim=%v lease=%v hb=%v overflow=%v",
			def.ClaimWait(), def.LeaseTime(), def.HeartbeatMax(), def.Overflow())
	}
	if !slices.Equal(def.Arches(), []string{"x64"}) {
		t.Errorf("default Arches() = %v", def.Arches())
	}

	custom := PoolConfig{
		ClaimTimeout: 12, Lease: 120, HeartbeatTimeout: 45, OverflowAfter: 90,
		Arch: []string{"x64", "arm64"},
	}
	if custom.ClaimWait() != 12*time.Second || custom.LeaseTime() != 120*time.Second ||
		custom.HeartbeatMax() != 45*time.Second || custom.Overflow() != 90*time.Second {
		t.Errorf("custom durations: claim=%v lease=%v hb=%v overflow=%v",
			custom.ClaimWait(), custom.LeaseTime(), custom.HeartbeatMax(), custom.Overflow())
	}
	if !slices.Equal(custom.Arches(), []string{"x64", "arm64"}) {
		t.Errorf("custom Arches() = %v", custom.Arches())
	}

	repoCases := []struct {
		allowed []string
		repo    string
		want    bool
	}{
		{nil, "acme/api", true},
		{nil, "", true},
		{[]string{"acme/api", "beta/*"}, "acme/api", true},
		{[]string{"acme/api", "beta/*"}, "ACME/API", true},
		{[]string{"acme/api", "beta/*"}, "beta/worker", true},
		{[]string{"acme/api", "beta/*"}, "acme/other", false},
		{[]string{"acme/api"}, "noslash", false},
		{[]string{"acme/api"}, "/noowner", false},
	}
	for _, tc := range repoCases {
		p := PoolConfig{AllowedRepos: tc.allowed}
		if got := p.AllowsRepo(tc.repo); got != tc.want {
			t.Errorf("AllowsRepo(%v, %q) = %v, want %v", tc.allowed, tc.repo, got, tc.want)
		}
	}
}

func TestParseHashes(t *testing.T) {
	binA, _ := hex.DecodeString(testHashA)
	binB, _ := hex.DecodeString(testHashB)
	cases := []struct {
		name    string
		in      string
		want    [][]byte
		wantErr bool
	}{
		{"empty", "", nil, false},
		{"comments_and_revoked", "# old token\nrevoked\r\n  REVOKED , \n", nil, false},
		{"mixed_separators_and_prefix", "# active\nsha256:" + strings.ToUpper(testHashA) + ",\r\n" + testHashB + "\n", [][]byte{binA, binB}, false},
		{"short_hex", "012345", nil, true},
		{"non_hex", strings.Repeat("z", 64), nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseHashes(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("len = %d, want %d", len(got), len(tc.want))
			}
			for i := range got {
				if !bytes.Equal(got[i], tc.want[i]) {
					t.Errorf("hash[%d] = %x, want %x", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestParseValidateAndPoolLookup(t *testing.T) {
	emptyCfg, err := Parse("   \n\t ")
	if err != nil || len(emptyCfg.Pools) != 0 {
		t.Fatalf("empty Parse = %+v, %v", emptyCfg, err)
	}

	validJSON := `[
		{"name":" Zeta ","order":2,"token_sha256_file":"/etc/tokens","allowed_repos":[" Acme/App ","Beta/*"],"arch":["x64","arm64"]},
		{"name":"alpha","order":2,"token_sha256":"` + testHashA + `"},
		{"name":"first","order":1,"token_sha256":"` + testHashB + `","overflow_after":1800}
	]`
	cfg, err := Parse(validJSON)
	if err != nil {
		t.Fatalf("valid Parse: %v", err)
	}
	gotOrder := []string{cfg.Pools[0].Name, cfg.Pools[1].Name, cfg.Pools[2].Name}
	if !slices.Equal(gotOrder, []string{"first", "alpha", "zeta"}) {
		t.Errorf("sorted order = %v, want [first alpha zeta]", gotOrder)
	}
	zeta, ok := cfg.Pool("zeta")
	if !ok || !slices.Equal(zeta.AllowedRepos, []string{"acme/app", "beta/*"}) {
		t.Errorf("Pool(zeta) = %+v, %v", zeta, ok)
	}
	if _, ok := cfg.Pool("missing"); ok {
		t.Error("Pool(missing) returned true")
	}

	errCases := []struct {
		name string
		text string
		want string
	}{
		{"bad_json", `[{"name":`, "bad JSON"},
		{"bad_name_chars", `[{"name":"-bad","token_sha256":"` + testHashA + `"}]`, "name must match"},
		{"reserved_cloud", `[{"name":" CLOUD ","token_sha256":"` + testHashA + `"}]`, "reserved for the cloud launcher"},
		{"duplicate_name", `[{"name":"lab","token_sha256":"` + testHashA + `"},{"name":"LAB","token_sha256":"` + testHashB + `"}]`, "two pools have this name"},
		{"missing_token_hash", `[{"name":"lab"}]`, "no token hash"},
		{"invalid_token_hash", `[{"name":"lab","token_sha256":"1234"}]`, "64 hex characters"},
		{"bad_repo_no_slash", `[{"name":"lab","token_sha256":"` + testHashA + `","allowed_repos":["acme"]}]`, "allowed_repos entry"},
		{"bad_repo_dot", `[{"name":"lab","token_sha256":"` + testHashA + `","allowed_repos":["acme/."]}]`, "allowed_repos entry"},
		{"bad_repo_dotdot", `[{"name":"lab","token_sha256":"` + testHashA + `","allowed_repos":["acme/.."]}]`, "allowed_repos entry"},
		{"bad_arch", `[{"name":"lab","token_sha256":"` + testHashA + `","arch":["386"]}]`, "arch must be x64 or arm64"},
		{"overflow_too_large", `[{"name":"lab","token_sha256":"` + testHashA + `","overflow_after":1801}]`, "overflow_after is more than"},
		{"negative_max_cpu", `[{"name":"lab","token_sha256":"` + testHashA + `","max_cpu":-1}]`, "negative number"},
		{"negative_lease", `[{"name":"lab","token_sha256":"` + testHashA + `","lease":-5}]`, "negative number"},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.text)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Parse() err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestRoomAndStatusOf(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	pool := PoolConfig{Name: "lab", HeartbeatTimeout: 60}

	roomCases := []struct {
		name        string
		hbs         map[string]HeartbeatRecord
		offers      []Offer
		spec        JobSpec
		wantRoom    int
		wantHealthy bool
	}{
		{
			name:        "no_workers",
			wantRoom:    0,
			wantHealthy: false,
		},
		{
			name: "stale_and_unhealthy_only",
			hbs: map[string]HeartbeatRecord{
				"stale": {Heartbeat: Heartbeat{SlotsFree: 4, Healthy: true}, At: now.Add(-61 * time.Second)},
				"sick":  {Heartbeat: Heartbeat{SlotsFree: 4, Healthy: false}, At: now},
			},
			wantRoom:    0,
			wantHealthy: false,
		},
		{
			name: "cpu_and_ram_filters_keep_pool_healthy",
			hbs: map[string]HeartbeatRecord{
				"small-cpu": {Heartbeat: Heartbeat{SlotsFree: 2, CPUFree: 4, RAMFreeGB: 16, Healthy: true}, At: now},
				"small-ram": {Heartbeat: Heartbeat{SlotsFree: 2, CPUFree: 16, RAMFreeGB: 8, Healthy: true}, At: now},
			},
			spec:        JobSpec{CPU: 8, RAMGB: 16},
			wantRoom:    0,
			wantHealthy: true,
		},
		{
			name: "unknown_cpu_ram_and_offer_deductions",
			hbs: map[string]HeartbeatRecord{
				"w1": {Heartbeat: Heartbeat{SlotsFree: 3, Healthy: true}, At: now.Add(-20 * time.Second)},
				"w2": {Heartbeat: Heartbeat{SlotsFree: 2, CPUFree: 8, RAMFreeGB: 16, Healthy: true}, At: now.Add(-10 * time.Second)},
				"w3": {Heartbeat: Heartbeat{SlotsFree: -1, Healthy: true}, At: now.Add(-30 * time.Second)},
			},
			offers: []Offer{
				{ID: "open-1", State: OfferOpen},
				// Claimed after newest heartbeat (-10s): subtracts a slot.
				{ID: "claimed-after", State: OfferClaimed, ClaimedAt: now.Add(-5 * time.Second)},
				// Claimed before newest heartbeat (-10s): already reflected in SlotsFree.
				{ID: "claimed-before", State: OfferClaimed, ClaimedAt: now.Add(-15 * time.Second)},
				// Started offer: already reflected in SlotsFree.
				{ID: "started-1", State: OfferStarted},
			},
			spec:        JobSpec{CPU: 4, RAMGB: 8},
			wantRoom:    3, // (3 + 2 + 0) - 2
			wantHealthy: true,
		},
		{
			name: "more_offers_than_slots_clamps_to_zero",
			hbs: map[string]HeartbeatRecord{
				"w1": {Heartbeat: Heartbeat{SlotsFree: 1, Healthy: true}, At: now},
			},
			offers: []Offer{
				{ID: "o1", State: OfferOpen},
				{ID: "o2", State: OfferOpen},
			},
			wantRoom:    0,
			wantHealthy: true,
		},
	}
	for _, tc := range roomCases {
		t.Run(tc.name, func(t *testing.T) {
			gotRoom, gotHealthy := Room(pool, tc.hbs, tc.offers, tc.spec, now)
			if gotRoom != tc.wantRoom || gotHealthy != tc.wantHealthy {
				t.Errorf("Room() = (%d, %v), want (%d, %v)", gotRoom, gotHealthy, tc.wantRoom, tc.wantHealthy)
			}
		})
	}

	// StatusOf records newest heartbeat across all workers (even unhealthy) and counts all offer states.
	st := StatusOf(pool,
		map[string]HeartbeatRecord{
			"ok":   {Heartbeat: Heartbeat{SlotsFree: 2, Healthy: true}, At: now.Add(-10 * time.Second)},
			"sick": {Heartbeat: Heartbeat{SlotsFree: 4, Healthy: false}, At: now.Add(-2 * time.Second)},
		},
		[]Offer{
			{ID: "o1", State: OfferOpen},
			{ID: "o2", State: OfferClaimed, ClaimedAt: now.Add(-15 * time.Second)},
			{ID: "o3", State: OfferStarted},
		},
		now,
	)
	if st.Workers != 2 || st.HealthyWorkers != 1 || st.FreeSlots != 1 ||
		st.OpenOffers != 1 || st.ClaimedOffers != 1 || st.StartedOffers != 1 ||
		!st.LastHeartbeat.Equal(now.Add(-2*time.Second)) {
		t.Errorf("StatusOf = %+v", st)
	}
}

type failingStateStore struct {
	failKey string
	err     error
}

func (f failingStateStore) Get(_ context.Context, key string) ([]byte, string, error) {
	if key == f.failKey {
		return nil, "", f.err
	}
	return nil, "", nil
}

func (f failingStateStore) Put(context.Context, string, []byte, string) error { return nil }

func TestStateDecodeAndReadErrors(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	cfg := Config{Pools: []PoolConfig{{Name: "lab"}}}

	if got, err := DecodeOffers(nil); err != nil || got != nil {
		t.Errorf("DecodeOffers(nil) = %v, %v", got, err)
	}
	if _, err := DecodeOffers([]byte("{bad")); err == nil {
		t.Error("DecodeOffers({bad) expected error")
	}

	// Empty state store returns zero status without error.
	empty := &provider.MemState{}
	got, err := ReadStatus(ctx, empty, "staging", cfg, now)
	if err != nil || len(got) != 1 || got[0].Workers != 0 || got[0].FreeSlots != 0 {
		t.Errorf("ReadStatus(empty) = %+v, %v", got, err)
	}

	// Corrupt heartbeat JSON in state store.
	badHB := &provider.MemState{}
	_ = badHB.Put(ctx, HeartbeatKey("staging", "lab"), []byte("{bad"), "")
	if _, err := ReadStatus(ctx, badHB, "staging", cfg, now); err == nil {
		t.Error("ReadStatus(badHB) expected error")
	}

	// Corrupt offers JSON in state store.
	badOffers := &provider.MemState{}
	_ = badOffers.Put(ctx, OffersKey("staging", "lab"), []byte("{bad"), "")
	if _, err := ReadStatus(ctx, badOffers, "staging", cfg, now); err == nil {
		t.Error("ReadStatus(badOffers) expected error")
	}

	// Underlying StateStore.Get error on heartbeats and on offers.
	boom := errors.New("storage unavailable")
	if _, err := ReadStatus(ctx, failingStateStore{failKey: HeartbeatKey("staging", "lab"), err: boom}, "staging", cfg, now); !errors.Is(err, boom) {
		t.Errorf("ReadStatus(hb store err) = %v, want %v", err, boom)
	}
	if _, err := ReadStatus(ctx, failingStateStore{failKey: OffersKey("staging", "lab"), err: boom}, "staging", cfg, now); !errors.Is(err, boom) {
		t.Errorf("ReadStatus(offers store err) = %v, want %v", err, boom)
	}
}
