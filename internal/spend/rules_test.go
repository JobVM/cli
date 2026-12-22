// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package spend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// TestStatusOwnerLimitReached: at 83% of an owner limit, the state is
// warning. At 100%, new jobs of the owner are refused: the state must not
// go back to ok.
func TestStatusOwnerLimitReached(t *testing.T) {
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	lim := Limits{MonthlyUSD: 100, OwnerMonthlyUSD: map[string]float64{"acme": 30, "beta": 40}}
	s := BuildStatus(lim, Totals{Date: "2026-11-21", MonUSD: 31, Owners: map[string]float64{"acme": 30}}, Stop{}, 0, 0, now)
	if s.State != StateSoft || len(s.Reasons) != 1 || !strings.Contains(s.Reasons[0], "owner acme is reached") {
		t.Errorf("state %q, reasons %q; want warning and the owner limit", s.State, s.Reasons)
	}
}

// TestStatusFields: the status has the settings and each reason once.
func TestStatusFields(t *testing.T) {
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	lim := Limits{DailyUSD: 10, MonthlyUSD: 100, OwnerMonthlyUSD: map[string]float64{"a": 50, "b": 50}, SoftRatio: 0.5, BudgetStopRatio: 0.9}
	tot := Totals{Date: "2026-11-21", DayUSD: 10, MonUSD: 60}
	s := BuildStatus(lim, tot, Stop{Stopped: true, Reason: "why"}, 5, 40, now)
	if s.State != StateStopped || len(s.Reasons) != 3 || s.Reasons[0] != "budget stop: why" ||
		!strings.Contains(s.Reasons[1], "daily spend limit is reached") || !strings.Contains(s.Reasons[2], "monthly spend limit is at 60%") {
		t.Errorf("state %q, reasons %q", s.State, s.Reasons)
	}
	if s.Limits.DailyUSD != 10 || s.Limits.MonthlyUSD != 100 || len(s.Limits.Owners) != 2 || s.Limits.SoftRatio != 0.5 ||
		s.Limits.StopRatio != 0.9 || s.Caps.MaxVMs != 5 || s.Caps.MaxVCPUs != 40 || s.Totals.DayUSD != 10 || !s.Now.Equal(now) {
		t.Errorf("status %+v", s)
	}
	// With no owner limit, the install limits still count.
	if s := BuildStatus(Limits{DailyUSD: 10}, tot, Stop{}, 0, 0, now); s.State != StateLimit {
		t.Errorf("no owners: state %q; want %q", s.State, StateLimit)
	}
}

// TestCheckBorders: the borders of the refusal and of the soft warning.
func TestCheckBorders(t *testing.T) {
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	owners := map[string]float64{"acme": 10, "zero": 0, "": 5}
	for _, c := range []struct {
		name  string
		lim   Limits
		tot   Totals
		owner string
		kind  string // "": no refusal
		soft  int
	}{
		{"at the limit", Limits{DailyUSD: 10}, Totals{DayUSD: 10}, "acme", KindDaily, 0},
		{"just below", Limits{DailyUSD: 10}, Totals{DayUSD: 9.99}, "acme", "", 1},
		{"at the soft ratio", Limits{DailyUSD: 10, SoftRatio: 0.5}, Totals{DayUSD: 5}, "acme", "", 1},
		{"below the soft ratio", Limits{DailyUSD: 10, SoftRatio: 0.5}, Totals{DayUSD: 4.99}, "acme", "", 0},
		{"the first limit gives the reason", Limits{DailyUSD: 10, MonthlyUSD: 20}, Totals{DayUSD: 10, MonUSD: 20}, "acme", KindDaily, 0},
		{"owner limit, other case", Limits{OwnerMonthlyUSD: owners}, Totals{Owners: map[string]float64{"acme": 10}}, "ACME", KindOwner, 0},
		{"an owner limit of 0 is no limit", Limits{OwnerMonthlyUSD: owners}, Totals{}, "zero", "", 0},
		{"an owner with no limit", Limits{OwnerMonthlyUSD: owners}, Totals{Owners: map[string]float64{"other": 99}}, "other", "", 0},
		{"no owner", Limits{OwnerMonthlyUSD: owners}, Totals{Owners: map[string]float64{"": 99}}, "", "", 0},
	} {
		d := Check(c.lim, c.tot, Stop{}, c.owner, now)
		if d.Refuse != (c.kind != "") || d.Kind != c.kind || len(d.Soft) != c.soft {
			t.Errorf("%s: %+v; want kind %q, %d warnings", c.name, d, c.kind, c.soft)
		}
	}
}

// TestLimitsOn: each limit alone turns the check on.
func TestLimitsOn(t *testing.T) {
	for _, c := range []struct {
		l  Limits
		on bool
	}{
		{Limits{}, false}, {Limits{SoftRatio: 0.5, BudgetStopRatio: 1}, false}, {Limits{OwnerMonthlyUSD: map[string]float64{}}, false},
		{Limits{DailyUSD: 0.1}, true}, {Limits{MonthlyUSD: 0.1}, true}, {Limits{OwnerMonthlyUSD: map[string]float64{"a": 1}}, true},
	} {
		if c.l.On() != c.on {
			t.Errorf("%+v: on %v", c.l, c.l.On())
		}
	}
}

// TestProblemsEach: each bad setting gives its own problem. NaN is
// important: a comparison with NaN is false, so the limit never refuses.
func TestProblemsEach(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
	own := func(v float64) map[string]float64 { return map[string]float64{"a": v} }
	for _, c := range []struct {
		l    Limits
		want string // "": no problem
	}{
		{Limits{DailyUSD: -1}, "spend_limit_daily_usd"},
		{Limits{DailyUSD: nan}, "spend_limit_daily_usd"},
		{Limits{MonthlyUSD: nan}, "spend_limit_monthly_usd"},
		{Limits{MonthlyUSD: inf}, "spend_limit_monthly_usd"},
		{Limits{OwnerMonthlyUSD: own(nan)}, "spend_limit_owners[a]"},
		{Limits{OwnerMonthlyUSD: own(inf)}, "spend_limit_owners[a]"},
		{Limits{OwnerMonthlyUSD: own(0)}, "spend_limit_owners[a]"},
		{Limits{MonthlyUSD: 5, OwnerMonthlyUSD: own(6)}, "the owner limit never applies"},
		{Limits{MonthlyUSD: 5, OwnerMonthlyUSD: own(5)}, ""},
		{Limits{OwnerMonthlyUSD: own(6)}, ""},
		{Limits{DailyUSD: 6, MonthlyUSD: 5}, "the daily limit never applies"},
		{Limits{DailyUSD: 5, MonthlyUSD: 5}, ""},
		{Limits{DailyUSD: 6}, ""},
		{Limits{SoftRatio: -0.1}, "spend_soft_percent is -10%"},
		{Limits{SoftRatio: 1}, "spend_soft_percent is 100%"},
		{Limits{BudgetStopRatio: -0.5}, "budget_stop_percent is -50%"},
	} {
		p := c.l.Problems()
		if c.want == "" && len(p) != 0 || c.want != "" && (len(p) != 1 || !strings.Contains(p[0], c.want)) {
			t.Errorf("%+v: %q; want %q", c.l, p, c.want)
		}
	}
	for _, s := range []string{"=5", "acme=", "acme=x", "acme=5,beta"} {
		if m, err := ParseOwnerLimits(s); err == nil {
			t.Errorf("%q: %v, no error", s, m)
		}
	}
}

// TestAddRules: an amount that is not a positive number changes nothing.
// The day and the month are UTC. A negative ID is an ID.
func TestAddRules(t *testing.T) {
	ctx := context.Background()
	l := newLedger()
	now := time.Date(2026, 11, 30, 23, 30, 0, 0, time.UTC)
	for _, v := range []float64{0, -5, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := l.Add(ctx, now, "acme", v, 1); err != nil {
			t.Fatal(err)
		}
	}
	east := now.In(time.FixedZone("east", 3*3600)) // already December there
	if err := l.Add(ctx, east, "Acme", 2, -13); err != nil {
		t.Fatal(err)
	}
	tot, err := l.Totals(ctx, east)
	if err != nil || tot.Date != "2026-11-30" || tot.DayUSD != 2 || tot.MonUSD != 2 || tot.Owners["acme"] != 2 {
		t.Errorf("totals %+v %v", tot, err)
	}
}

// TestCachedTotalsFollowAdd: the totals in the memory cache get each add
// at once, for the right day and month. The caller cannot change them.
func TestCachedTotalsFollowAdd(t *testing.T) {
	ctx := context.Background()
	l := &Ledger{Store: &provider.MemState{}, TTL: time.Hour}
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	add := func(at time.Time, owner string, usd float64) {
		t.Helper()
		if err := l.Add(ctx, at, owner, usd, 1); err != nil {
			t.Fatal(err)
		}
	}
	add(now, "acme", 1)
	tot, err := l.Totals(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	tot.Owners["acme"] = 99
	add(now, "acme", 2)
	add(now, "", 4)
	add(now.AddDate(0, 0, -1), "beta", 8)
	add(now.AddDate(0, -1, 0), "acme", 16) // the last month
	got, err := l.Totals(ctx, now.Add(time.Minute))
	if err != nil || got.DayUSD != 7 || got.MonUSD != 15 || got.Owners["acme"] != 3 || got.Owners["beta"] != 8 {
		t.Errorf("cached totals %+v %v; want day 7, month 15, acme 3, beta 8", got, err)
	}
	fresh, err := (&Ledger{Store: l.Store, TTL: -1}).Totals(ctx, now)
	if err != nil || fresh.DayUSD != got.DayUSD || fresh.MonUSD != got.MonUSD || fresh.Owners["acme"] != got.Owners["acme"] {
		t.Errorf("stored totals %+v %v; want the cached totals %+v", fresh, err, got)
	}
	// The cache of a day does not count for the next day.
	if next, err := l.Totals(ctx, now.Add(15*time.Hour)); err != nil || next.DayUSD != 0 || next.MonUSD != 15 {
		t.Errorf("next day %+v %v; want day 0, month 15", next, err)
	}
}

// TestWarnOnceMonths: one warning for each key and month, also with a
// store error between.
func TestWarnOnceMonths(t *testing.T) {
	ctx := context.Background()
	st := &failGetState{}
	l := &Ledger{Store: st}
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	st.setFail(true)
	if first, err := l.WarnOnce(ctx, "k", now); first || err == nil {
		t.Errorf("store error: first %v, err %v", first, err)
	}
	st.setFail(false)
	for i, c := range []struct {
		key  string
		at   time.Time
		want bool
	}{{"k", now, true}, {"k", now, false}, {"k2", now, true}, {"k", now.AddDate(0, 1, 0), true}, {"k", now.AddDate(0, 1, 0), false}} {
		if first, err := l.WarnOnce(ctx, c.key, c.at); err != nil || first != c.want {
			t.Errorf("call %d: %v %v; want %v", i, first, err, c.want)
		}
	}
}

// TestApplyBudgetBorders: the stop starts at the ratio, not above it. A
// notice with no amount changes nothing. A stop of a past budget month
// does not hide a new stop.
func TestApplyBudgetBorders(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	nov := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	l := newLedger()
	for _, c := range []struct {
		cost, amount float64
		out          string
	}{{100, 0, BudgetNoValue}, {100, -1, BudgetNoValue}, {89.9, 100, BudgetBelow}, {90, 100, BudgetStopped}, {95, 100, BudgetAlready}} {
		out, _, err := l.ApplyBudget(ctx, Notification{BudgetDisplayName: "b", CostAmount: c.cost, BudgetAmount: c.amount, CostIntervalStart: nov, CurrencyCode: "USD"}, 0.9, now)
		if err != nil || out != c.out {
			t.Errorf("%v of %v: %q %v; want %q", c.cost, c.amount, out, err, c.out)
		}
	}
	st, err := l.GetStop(ctx, now)
	if err != nil || !st.Active(now) || !strings.Contains(st.Reason, "at 90% (90.00 of 100.00 USD); the stop percent is 90%") ||
		st.CostAmount != 95 || st.BudgetAmount != 100 || st.Currency != "USD" || !st.LastNotice.Equal(now) {
		t.Errorf("stop %+v %v", st, err)
	}
	// December: below the ratio clears the old stop; over it stops again.
	dec := now.AddDate(0, 1, 0)
	n := Notification{BudgetDisplayName: "b", CostAmount: 1, BudgetAmount: 100, CostIntervalStart: nov.AddDate(0, 1, 0)}
	if out, st, err := l.ApplyBudget(ctx, n, 0.9, dec); err != nil || out != BudgetBelow || st.Stopped || st.Reason != "" {
		t.Errorf("December below: %q %+v %v", out, st, err)
	}
	n.CostAmount = 100
	if out, st, err := l.ApplyBudget(ctx, n, 0.9, dec); err != nil || out != BudgetStopped || !st.Active(dec) {
		t.Errorf("December over: %q %+v %v", out, st, err)
	}
	if _, _, err := (&Ledger{Store: errStore{}, TTL: -1}).ApplyBudget(ctx, n, 0.9, dec); err == nil {
		t.Error("store error: no error")
	}
}

type errStore struct{}

func (errStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("store down")
}
func (errStore) Put(context.Context, string, []byte, string) error { return errors.New("store down") }

// TestResumeWithoutMonthEnd: a notice with no interval start gives a stop
// with no end. The resume must then hold until the end of the UTC month;
// if not, the next notice stops the jobs again.
func TestResumeWithoutMonthEnd(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	l := newLedger()
	n := Notification{BudgetDisplayName: "b", CostAmount: 100, BudgetAmount: 100}
	if out, st, err := l.ApplyBudget(ctx, n, 1, now); err != nil || out != BudgetStopped || !st.Active(now.AddDate(1, 0, 0)) {
		t.Fatalf("stop: %q %+v %v", out, st, err)
	}
	st, err := l.Resume(ctx, "ops", now)
	if err != nil || !st.ResumedUntil.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("resume: %+v %v; want until 2027-01-01", st, err)
	}
	if out, _, err := l.ApplyBudget(ctx, n, 1, now.Add(time.Minute)); err != nil || out != BudgetResumed {
		t.Errorf("notice after the resume: %q %v", out, err)
	}
}

// TestPeriodEnds: the next UTC day and month, also for a local time.
func TestPeriodEnds(t *testing.T) {
	west := time.Date(2026, 12, 31, 20, 0, 0, 0, time.FixedZone("west", -8*3600)) // 2027-01-01 04:00 UTC
	if got := DayEnd(west); !got.Equal(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("day end %v", got)
	}
	if got := MonthEnd(west); !got.Equal(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("month end %v", got)
	}
	n := Notification{}
	if !n.IntervalEnd().IsZero() || n.Month() != "" {
		t.Errorf("no interval start: end %v, month %q", n.IntervalEnd(), n.Month())
	}
	// Midnight on 1 December at +14 h is 10:00 UTC on 30 November.
	n.CostIntervalStart = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	if n.Month() != "2026-12" {
		t.Errorf("month %q; want 2026-12", n.Month())
	}
}

// TestParsePushRefuses: a message that is not a budget notification must
// not stop the jobs.
func TestParsePushRefuses(t *testing.T) {
	body := func(attrs map[string]string, data string) []byte {
		b, _ := json.Marshal(map[string]any{"subscription": "s", "message": map[string]any{
			"attributes": attrs, "data": base64.StdEncoding.EncodeToString([]byte(data)), "message_id": "m2"}})
		return b
	}
	const ok = `{"budgetDisplayName":"b","costAmount":1,"budgetAmount":2}`
	for name, c := range map[string]struct {
		body []byte
		ok   bool
	}{
		"name only":          {body(nil, ok), true},
		"ID only":            {body(map[string]string{"budgetId": "x"}, `{"budgetAmount":2}`), true},
		"no name and no ID":  {body(nil, `{"budgetAmount":2}`), false},
		"no amount":          {body(nil, `{"budgetDisplayName":"b"}`), false},
		"a negative amount":  {body(nil, `{"budgetDisplayName":"b","budgetAmount":-2}`), false},
		"schema 1.1":         {body(map[string]string{"schemaVersion": "1.1"}, ok), true},
		"schema 2.0":         {body(map[string]string{"schemaVersion": "2.0"}, ok), false},
		"data is not JSON":   {body(nil, "x"), false},
		"data is not base64": {[]byte(`{"message":{"data":"!!"}}`), false},
		"not JSON":           {[]byte("x"), false},
	} {
		n, _, err := ParsePush(c.body)
		if (err == nil) != c.ok {
			t.Errorf("%s: %+v %v", name, n, err)
		}
		if err == nil && n.MessageID != "m2" {
			t.Errorf("%s: message ID %q", name, n.MessageID)
		}
	}
}

// TestUSDSmall: a small amount does not print as 0.00.
func TestUSDSmall(t *testing.T) {
	for v, want := range map[float64]string{0: "0.00", 0.01: "0.01", 0.0042: "0.0042", -0.0042: "-0.0042", -5: "-5.00", 12.345: "12.35"} {
		if got := usd(v); got != want {
			t.Errorf("%v: %q; want %q", v, got, want)
		}
	}
}
