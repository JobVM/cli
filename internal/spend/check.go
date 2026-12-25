// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package spend

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Limit kinds (the metric label "limit" and the log key "limit").
const (
	KindDaily   = "daily"
	KindMonthly = "monthly"
	KindOwner   = "owner"
	KindBudget  = "budget"
)

// Decision is the result of Check for one new job.
type Decision struct {
	Refuse bool
	Kind   string // the limit that refuses the job
	Reason string // safe text for the job log and the controller log
	// Soft lists the limits over the soft ratio (for the warnings).
	Soft []Warning
}

// Warning is one limit over its soft ratio.
type Warning struct {
	Key  string // unique for the limit and period, for WarnOnce
	Kind string
	Text string
}

// BudgetReason is the refusal text of an active budget stop.
func BudgetReason(stop Stop) string {
	return "the cloud budget stop is active: " + stop.Reason +
		". New jobs wait for an operator (jobvm spend resume) or the next budget month."
}

// Check decides if a new job of owner can get a VM. Running jobs are
// never stopped: the check runs before a launch only.
func Check(lim Limits, t Totals, stop Stop, owner string, now time.Time) Decision {
	var d Decision
	if stop.Active(now) {
		d.Refuse, d.Kind, d.Reason = true, KindBudget, BudgetReason(stop)
		return d
	}
	type lim1 struct {
		kind, key, what, until string
		used, max              float64
	}
	owner = strings.ToLower(owner)
	var ls []lim1
	if lim.DailyUSD > 0 {
		ls = append(ls, lim1{KindDaily, "daily-" + t.Date, "the daily spend limit", DayEnd(now).Format(time.RFC3339), t.DayUSD, lim.DailyUSD})
	}
	if lim.MonthlyUSD > 0 {
		ls = append(ls, lim1{KindMonthly, "monthly", "the monthly spend limit", MonthEnd(now).Format(time.RFC3339), t.MonUSD, lim.MonthlyUSD})
	}
	if v, ok := lim.OwnerMonthlyUSD[owner]; ok && owner != "" && v > 0 {
		ls = append(ls, lim1{KindOwner, "owner-" + owner, "the monthly spend limit of owner " + owner, MonthEnd(now).Format(time.RFC3339), t.Owners[owner], v})
	}
	for _, x := range ls {
		switch {
		case x.used >= x.max && !d.Refuse:
			d.Refuse, d.Kind = true, x.kind
			d.Reason = fmt.Sprintf("%s is reached (estimate %s of %s USD); new jobs are refused until %s (UTC). Ask your JobVM administrator to raise the limit.",
				x.what, usd(x.used), usd(x.max), x.until)
		case x.used >= x.max*lim.soft() && x.used < x.max:
			d.Soft = append(d.Soft, Warning{Key: x.key, Kind: x.kind,
				Text: fmt.Sprintf("%s is at %.0f%% (estimate %s of %s USD)", x.what, 100*x.used/x.max, usd(x.used), usd(x.max))})
		}
	}
	return d
}

// Notification is one Cloud Billing budget notification. The fields are
// the JSON data of the Pub/Sub message, and the message attributes. See
// https://cloud.google.com/billing/docs/how-to/budgets-programmatic-notifications
// (format "Notification format", read 2026-11-21).
type Notification struct {
	BudgetDisplayName string `json:"budgetDisplayName"`
	// AlertThresholdExceeded is set only when the notice crosses a
	// threshold rule of the budget (0.5 for 50%).
	AlertThresholdExceeded    float64   `json:"alertThresholdExceeded,omitempty"`
	ForecastThresholdExceeded float64   `json:"forecastThresholdExceeded,omitempty"`
	CostAmount                float64   `json:"costAmount"`
	CostIntervalStart         time.Time `json:"costIntervalStart"`
	BudgetAmount              float64   `json:"budgetAmount"`
	BudgetAmountType          string    `json:"budgetAmountType"`
	CurrencyCode              string    `json:"currencyCode"`

	// Message attributes.
	BillingAccountID string `json:"-"`
	BudgetID         string `json:"-"`
	SchemaVersion    string `json:"-"`
	MessageID        string `json:"-"`
}

// pushEnvelope is the body of a Pub/Sub push request.
type pushEnvelope struct {
	Message struct {
		Attributes map[string]string `json:"attributes"`
		Data       string            `json:"data"`
		MessageID  string            `json:"messageId"`
		// Some clients send message_id; Pub/Sub sends both.
		MessageID2 string `json:"message_id"`
	} `json:"message"`
	Subscription string `json:"subscription"`
}

// ErrNotBudget tells that a push message is not a budget notification.
var ErrNotBudget = errors.New("spend: the message is not a budget notification")

// ParsePush reads a Pub/Sub push body with a budget notification.
func ParsePush(body []byte) (Notification, string, error) {
	var env pushEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return Notification{}, "", fmt.Errorf("spend: push body: %w", err)
	}
	data, err := base64.StdEncoding.DecodeString(env.Message.Data)
	if err != nil {
		return Notification{}, env.Subscription, fmt.Errorf("spend: message data: %w", err)
	}
	var n Notification
	if err := json.Unmarshal(data, &n); err != nil {
		return Notification{}, env.Subscription, fmt.Errorf("spend: notification: %w", err)
	}
	a := env.Message.Attributes
	n.BillingAccountID, n.BudgetID, n.SchemaVersion = a["billingAccountId"], a["budgetId"], a["schemaVersion"]
	n.MessageID = env.Message.MessageID
	if n.MessageID == "" {
		n.MessageID = env.Message.MessageID2
	}
	if (n.BudgetID == "" && n.BudgetDisplayName == "") || n.BudgetAmount <= 0 {
		return Notification{}, env.Subscription, ErrNotBudget
	}
	if n.SchemaVersion != "" && !strings.HasPrefix(n.SchemaVersion, "1.") {
		return Notification{}, env.Subscription, fmt.Errorf("spend: unknown schema version %q", n.SchemaVersion)
	}
	return n, env.Subscription, nil
}

// IntervalEnd returns the end of the budget month of the notice: the
// interval start plus one month. The interval starts at midnight on the
// first day of the month in the time zone of the billing account (for
// example 2026-11-01T07:00:00Z for Pacific time). A daylight saving
// change can move the real end by one hour.
func (n Notification) IntervalEnd() time.Time {
	if n.CostIntervalStart.IsZero() {
		return time.Time{}
	}
	return n.CostIntervalStart.AddDate(0, 1, 0)
}

// Month returns the budget month (YYYY-MM) of the notice: the UTC month
// of the interval start + 14 h. All time zone offsets are from -12 h to
// +14 h, so this is the month in the time zone of the billing account.
func (n Notification) Month() string {
	if n.CostIntervalStart.IsZero() {
		return ""
	}
	return n.CostIntervalStart.UTC().Add(14 * time.Hour).Format("2006-01")
}

// State names for Status.State.
const (
	StateOK      = "ok"
	StateSoft    = "warning"
	StateLimit   = "limit_reached"
	StateStopped = "stopped"
)

// Status is the output of "jobvm spend status".
type Status struct {
	Now    time.Time `json:"now"`
	Totals Totals    `json:"totals"`
	Limits struct {
		DailyUSD   float64            `json:"daily_usd"`
		MonthlyUSD float64            `json:"monthly_usd"`
		Owners     map[string]float64 `json:"owners,omitempty"`
		SoftRatio  float64            `json:"soft_ratio"`
		StopRatio  float64            `json:"budget_stop_ratio"`
	} `json:"limits"`
	Caps struct {
		MaxVMs   int `json:"max_vms"`
		MaxVCPUs int `json:"max_vcpus"`
	} `json:"caps"`
	Stop    Stop     `json:"budget"`
	State   string   `json:"state"`
	Reasons []string `json:"reasons,omitempty"`
}

// BuildStatus puts the parts of the status together.
func BuildStatus(lim Limits, t Totals, stop Stop, maxVMs, maxVCPUs int, now time.Time) Status {
	var s Status
	s.Now, s.Totals, s.Stop = now.UTC(), t, stop
	s.Limits.DailyUSD, s.Limits.MonthlyUSD, s.Limits.Owners = lim.DailyUSD, lim.MonthlyUSD, lim.OwnerMonthlyUSD
	s.Limits.SoftRatio, s.Limits.StopRatio = lim.soft(), lim.StopRatio()
	s.Caps.MaxVMs, s.Caps.MaxVCPUs = maxVMs, maxVCPUs
	s.State = StateOK
	if stop.Active(now) {
		s.State = StateStopped
		s.Reasons = append(s.Reasons, "budget stop: "+stop.Reason)
	}
	// Each owner with a limit, not only one owner.
	owners := make([]string, 0, len(lim.OwnerMonthlyUSD))
	for o := range lim.OwnerMonthlyUSD {
		owners = append(owners, o)
	}
	slices.Sort(owners)
	if len(owners) == 0 {
		owners = []string{""}
	}
	seen := map[string]bool{}
	for _, o := range owners {
		d := Check(lim, t, Stop{}, o, now)
		if d.Refuse && !seen[d.Reason] {
			seen[d.Reason] = true
			switch {
			case s.State == StateStopped:
			case d.Kind != KindOwner:
				s.State = StateLimit
			case s.State == StateOK:
				// Only the new jobs of one owner are refused: the install
				// is not at its limit, but it is not ok.
				s.State = StateSoft
			}
			s.Reasons = append(s.Reasons, d.Reason)
		}
		for _, w := range d.Soft {
			if !seen[w.Text] {
				seen[w.Text] = true
				if s.State == StateOK {
					s.State = StateSoft
				}
				s.Reasons = append(s.Reasons, w.Text)
			}
		}
	}
	return s
}

// usd formats an amount with 2 decimals, or with 4 significant digits when
// it is below 0.01 USD (a small test limit must not print as 0.00).
func usd(v float64) string {
	if v != 0 && v < 0.01 && v > -0.01 {
		return fmt.Sprintf("%.4g", v)
	}
	return fmt.Sprintf("%.2f", v)
}
