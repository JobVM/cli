// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package spend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

var ctx = context.Background()

func newLedger() *Ledger { return &Ledger{Store: &provider.MemState{}, Env: "production", TTL: -1} }

func TestLedgerDayMonthAndRollover(t *testing.T) {
	l := newLedger()
	nov30 := time.Date(2026, 11, 30, 23, 50, 0, 0, time.UTC)
	for i, usd := range []float64{1.5, 2.25, 0.25} {
		if err := l.Add(ctx, nov30, "Acme", usd, int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Add(ctx, nov30.Add(-48*time.Hour), "other", 4, 99); err != nil {
		t.Fatal(err)
	}
	tot, err := l.Totals(ctx, nov30)
	if err != nil {
		t.Fatal(err)
	}
	if tot.DayUSD != 4 || tot.MonUSD != 8 || tot.Owners["acme"] != 4 || tot.Owners["other"] != 4 || tot.Date != "2026-11-30" || tot.Month != "2026-11" {
		t.Fatalf("totals %+v", tot)
	}
	// The next UTC day is a new month: day and month start from zero.
	dec1 := nov30.Add(20 * time.Minute)
	tot, err = l.Totals(ctx, dec1)
	if err != nil {
		t.Fatal(err)
	}
	if tot.DayUSD != 0 || tot.MonUSD != 0 || len(tot.Owners) != 0 || tot.Month != "2026-12" {
		t.Fatalf("december totals %+v", tot)
	}
	// A VM of November that ends in December counts in December (the delete time).
	if err := l.Add(ctx, dec1, "acme", 1, 5); err != nil {
		t.Fatal(err)
	}
	if tot, _ = l.Totals(ctx, dec1); tot.DayUSD != 1 || tot.MonUSD != 1 {
		t.Fatalf("december totals %+v", tot)
	}
}

func TestLedgerSharedAndCached(t *testing.T) {
	st := &provider.MemState{}
	a := &Ledger{Store: st, Env: "production"}
	b := &Ledger{Store: st, Env: "production"}
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	if tot, _ := a.Totals(ctx, now); tot.DayUSD != 0 {
		t.Fatal(tot)
	}
	if err := b.Add(ctx, now, "acme", 3, 1); err != nil {
		t.Fatal(err)
	}
	// a has a cached value for the TTL; b sees its own write at once.
	if tot, _ := a.Totals(ctx, now.Add(time.Second)); tot.DayUSD != 0 {
		t.Fatalf("a: cache not used: %+v", tot)
	}
	if tot, _ := a.Totals(ctx, now.Add(DefaultCacheTTL+time.Second)); tot.DayUSD != 3 {
		t.Fatalf("a after the TTL: %+v", tot)
	}
	// Another environment has its own keys.
	c := &Ledger{Store: st, Env: "staging", TTL: -1}
	if tot, _ := c.Totals(ctx, now); tot.MonUSD != 0 {
		t.Fatalf("staging: %+v", tot)
	}
}

func TestCheckDailyLimitRefuses(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	lim := Limits{DailyUSD: 10, MonthlyUSD: 100}
	d := Check(lim, Totals{Date: "2026-11-21", DayUSD: 10.5, MonUSD: 50}, Stop{}, "acme", now)
	if !d.Refuse || d.Kind != KindDaily {
		t.Fatalf("decision %+v", d)
	}
	for _, want := range []string{"the daily spend limit is reached", "10.50 of 10.00 USD", "2026-11-22T00:00:00Z"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason %q: no %q", d.Reason, want)
		}
	}
	// Under the soft ratio: nothing. Over it: one warning, no refusal.
	if d := Check(lim, Totals{Date: "2026-11-21", DayUSD: 5}, Stop{}, "acme", now); d.Refuse || len(d.Soft) != 0 {
		t.Fatalf("decision %+v", d)
	}
	d = Check(lim, Totals{Date: "2026-11-21", DayUSD: 8.5, MonUSD: 85}, Stop{}, "acme", now)
	if d.Refuse || len(d.Soft) != 2 || d.Soft[0].Key != "daily-2026-11-21" || d.Soft[1].Key != "monthly" {
		t.Fatalf("decision %+v", d)
	}
	// Off: no limit at all.
	if d := Check(Limits{}, Totals{DayUSD: 1e6, MonUSD: 1e6}, Stop{}, "acme", now); d.Refuse || len(d.Soft) != 0 {
		t.Fatalf("decision %+v", d)
	}
}

func TestCheckOwnerLimit(t *testing.T) {
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	lim := Limits{OwnerMonthlyUSD: map[string]float64{"acme": 20}}
	tot := Totals{MonUSD: 500, Owners: map[string]float64{"acme": 20, "other": 400}}
	if d := Check(lim, tot, Stop{}, "ACME", now); !d.Refuse || d.Kind != KindOwner || !strings.Contains(d.Reason, "owner acme") {
		t.Fatalf("acme: %+v", d)
	}
	if d := Check(lim, tot, Stop{}, "other", now); d.Refuse {
		t.Fatalf("other has no limit: %+v", d)
	}
}

func TestProblems(t *testing.T) {
	if p := (Limits{DailyUSD: 10, MonthlyUSD: 200, OwnerMonthlyUSD: map[string]float64{"a": 50}}).Problems(); len(p) != 0 {
		t.Fatal(p)
	}
	p := Limits{DailyUSD: 300, MonthlyUSD: 200, OwnerMonthlyUSD: map[string]float64{"a": 500, "b": 0}, SoftRatio: 1.2, BudgetStopRatio: -1}.Problems()
	if len(p) != 5 {
		t.Fatalf("problems %q", p)
	}
	m, err := ParseOwnerLimits(" Acme=50, other=7.5 ")
	if err != nil || m["acme"] != 50 || m["other"] != 7.5 || FormatOwnerLimits(m) != "acme=50,other=7.5" {
		t.Fatal(m, err)
	}
	if _, err := ParseOwnerLimits("acme"); err == nil {
		t.Fatal("want an error")
	}
	if m, err := ParseOwnerLimits(""); err != nil || m != nil {
		t.Fatal(m, err)
	}
}

func TestWarnOnceAcrossInstances(t *testing.T) {
	st := &provider.MemState{}
	a, b := &Ledger{Store: st}, &Ledger{Store: st}
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	first, err := a.WarnOnce(ctx, "monthly", now)
	if err != nil || !first {
		t.Fatal(first, err)
	}
	if first, _ := b.WarnOnce(ctx, "monthly", now); first {
		t.Fatal("b logs the warning a second time")
	}
	if first, _ := a.WarnOnce(ctx, "monthly", now); first {
		t.Fatal("a logs the warning a second time")
	}
	// A new month: the warning comes again.
	if first, _ := b.WarnOnce(ctx, "monthly", now.AddDate(0, 1, 0)); !first {
		t.Fatal("no warning in the new month")
	}
}

// pushBody is a Pub/Sub push request with a budget notification in the
// format of the Cloud Billing docs ("Notification format").
func pushBody(t *testing.T, data string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"message": map[string]any{
			"attributes": map[string]string{
				"billingAccountId": "01D4EE-079462-DFD6EC",
				"budgetId":         "de72f49d-779b-4945-a127-4d6ce8def0bb",
				"schemaVersion":    "1.0",
			},
			"data":        base64.StdEncoding.EncodeToString([]byte(data)),
			"messageId":   "2934852323484758",
			"publishTime": "2026-11-21T09:10:11.123Z",
		},
		"subscription": "projects/p1/subscriptions/jobvm-budget-push",
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const docNotice = `{
  "budgetDisplayName": "JobVM p1",
  "alertThresholdExceeded": 1.0,
  "costAmount": 100.01,
  "costIntervalStart": "2026-11-01T07:00:00Z",
  "budgetAmount": 100.00,
  "budgetAmountType": "SPECIFIED_AMOUNT",
  "currencyCode": "USD"
}`

func TestParsePush(t *testing.T) {
	n, sub, err := ParsePush(pushBody(t, docNotice))
	if err != nil {
		t.Fatal(err)
	}
	if sub != "projects/p1/subscriptions/jobvm-budget-push" || n.BudgetDisplayName != "JobVM p1" || n.CostAmount != 100.01 ||
		n.BudgetAmount != 100 || n.AlertThresholdExceeded != 1 || n.CurrencyCode != "USD" || n.BudgetAmountType != "SPECIFIED_AMOUNT" ||
		n.BudgetID != "de72f49d-779b-4945-a127-4d6ce8def0bb" || n.BillingAccountID != "01D4EE-079462-DFD6EC" || n.SchemaVersion != "1.0" ||
		n.MessageID != "2934852323484758" {
		t.Fatalf("notice %+v", n)
	}
	if n.Month() != "2026-11" || !n.IntervalEnd().Equal(time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC)) {
		t.Fatalf("month %s end %s", n.Month(), n.IntervalEnd())
	}
	// A notice without a threshold (Cloud Billing sends one several times a day).
	n, _, err = ParsePush(pushBody(t, `{"budgetDisplayName":"b","costAmount":12.5,"costIntervalStart":"2026-11-01T00:00:00Z","budgetAmount":100,"budgetAmountType":"SPECIFIED_AMOUNT","currencyCode":"EUR"}`))
	if err != nil || n.AlertThresholdExceeded != 0 || n.CostAmount != 12.5 {
		t.Fatal(n, err)
	}
	// A time zone east of UTC: the month starts on the last day of the UTC month before.
	n.CostIntervalStart = time.Date(2026, 10, 31, 15, 0, 0, 0, time.UTC) // 2026-11-01 00:00 +09:00
	if n.Month() != "2026-11" {
		t.Fatal(n.Month())
	}
	for _, bad := range [][]byte{[]byte("{"), pushBody(t, "not json"), pushBody(t, `{}`)} {
		if _, _, err := ParsePush(bad); err == nil {
			t.Errorf("no error for %s", bad)
		}
	}
	b := pushBody(t, docNotice)
	b = []byte(strings.Replace(string(b), `"1.0"`, `"2.0"`, 1))
	if _, _, err := ParsePush(b); err == nil || !strings.Contains(err.Error(), "schema") {
		t.Errorf("schema 2.0: %v", err)
	}
}

func TestBudgetStopAndResume(t *testing.T) {
	l := newLedger()
	n, _, err := ParsePush(pushBody(t, docNotice))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 21, 9, 15, 0, 0, time.UTC)

	low := n
	low.CostAmount = 80
	if out, st, err := l.ApplyBudget(ctx, low, 1, now); err != nil || out != BudgetBelow || st.Active(now) {
		t.Fatal(out, st, err)
	}
	out, st, err := l.ApplyBudget(ctx, n, 1, now)
	if err != nil || out != BudgetStopped || !st.Active(now) || !st.Until.Equal(n.IntervalEnd()) {
		t.Fatal(out, st, err)
	}
	if !strings.Contains(st.Reason, "100%") || !strings.Contains(st.Reason, "100.01 of 100.00 USD") {
		t.Errorf("reason %q", st.Reason)
	}
	d := Check(Limits{}, Totals{}, st, "acme", now)
	if !d.Refuse || d.Kind != KindBudget || !strings.Contains(d.Reason, "jobvm spend resume") {
		t.Fatalf("decision %+v", d)
	}
	if out, _, _ := l.ApplyBudget(ctx, n, 1, now.Add(time.Hour)); out != BudgetAlready {
		t.Fatal(out)
	}

	// The operator resumes. Later notices of the same month do not stop again.
	st, err = l.Resume(ctx, "ops@example.com", now.Add(2*time.Hour))
	if err != nil || st.Active(now) || st.ResumedBy != "ops@example.com" || !st.ResumedUntil.Equal(n.IntervalEnd()) {
		t.Fatal(st, err)
	}
	if _, err := l.Resume(ctx, "x", now.Add(3*time.Hour)); !errors.Is(err, ErrNotStopped) {
		t.Fatal(err)
	}
	high := n
	high.CostAmount = 150
	if out, st, _ := l.ApplyBudget(ctx, high, 1, now.Add(4*time.Hour)); out != BudgetResumed || st.Active(now.Add(4*time.Hour)) {
		t.Fatal(out, st)
	}
	// A notice of the next month can stop again.
	dec := n
	dec.CostIntervalStart = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	decNow := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if out, st, _ := l.ApplyBudget(ctx, dec, 1, decNow); out != BudgetStopped || !st.Active(decNow) {
		t.Fatal(out, st)
	}
	// The stop ends with its budget month.
	jan := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	if st, _ := l.GetStop(ctx, jan); st.Active(jan) {
		t.Fatal("the stop must end with the month", st)
	}
	// A late notice of a past month changes nothing.
	if out, _, _ := l.ApplyBudget(ctx, n, 1, jan); out != BudgetOld {
		t.Fatal(out)
	}
	// A stop ratio of 120%: 100.01 of 100 is below.
	l2 := newLedger()
	if out, _, _ := l2.ApplyBudget(ctx, n, 1.2, now); out != BudgetBelow {
		t.Fatal(out)
	}
}

func TestBuildStatus(t *testing.T) {
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	lim := Limits{DailyUSD: 10, MonthlyUSD: 100, OwnerMonthlyUSD: map[string]float64{"acme": 30}}
	s := BuildStatus(lim, Totals{Date: "2026-11-21", DayUSD: 2, MonUSD: 20, Owners: map[string]float64{"acme": 25}}, Stop{}, 50, 400, now)
	if s.State != StateSoft || len(s.Reasons) != 1 || !strings.Contains(s.Reasons[0], "owner acme is at 83%") {
		t.Fatalf("status %+v", s)
	}
	s = BuildStatus(lim, Totals{Date: "2026-11-21", DayUSD: 12, MonUSD: 20}, Stop{}, 0, 0, now)
	if s.State != StateLimit {
		t.Fatalf("status %+v", s)
	}
	s = BuildStatus(lim, Totals{}, Stop{Stopped: true, Reason: "r", Until: now.Add(time.Hour)}, 0, 0, now)
	if s.State != StateStopped {
		t.Fatalf("status %+v", s)
	}
}

func TestDaySums(t *testing.T) {
	ctx := context.Background()
	l := &Ledger{Store: &provider.MemState{}}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	for i, at := range []time.Time{now, now.AddDate(0, 0, -1), now.AddDate(0, 0, -1), now.AddDate(0, 0, -5)} {
		if err := l.Add(ctx, at, "acme", 1.5, int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	got, at, err := l.DaySums(ctx, now, 14)
	want := map[string]float64{"2026-12-03": 1.5, "2026-12-02": 3, "2026-11-28": 1.5}
	if err != nil || !at.Equal(now) || len(got) != len(want) {
		t.Fatalf("%v %v %v", got, at, err)
	}
	for d, v := range want {
		if got[d] != v {
			t.Errorf("%s: %v, want %v", d, got[d], v)
		}
	}
	// The memory gives the old sum, and the time of its read.
	if err := l.Add(ctx, now, "acme", 1, 9); err != nil {
		t.Fatal(err)
	}
	if got, at, _ := l.DaySums(ctx, now.Add(time.Minute), 14); got["2026-12-03"] != 1.5 || !at.Equal(now) {
		t.Errorf("memory: %v %v", got, at)
	}
	if got, _, _ := l.DaySums(ctx, now.Add(DaysTTL), 14); got["2026-12-03"] != 2.5 {
		t.Errorf("after the TTL: %v", got)
	}
}
