// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// Spend controls: the doctor check gcp.spend, the spend settings of the
// controller env, and the state store client of "jobvm spend"
// (docs/spend-controls.md).

import (
	"bytes"
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/progress"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/spend"
	"github.com/jobvm/cli/provider"
)

const pubsubAPI = "https://pubsub.googleapis.com/v1/"

// SpendSettings are the spend settings in the env of the controller.
type SpendSettings struct {
	Limits       spend.Limits
	MaxVMs       int
	MaxVCPUs     int
	PushSA       string // JOBVM_BUDGET_PUSH_SA: the budget stop is on
	Subscription string // JOBVM_BUDGET_SUBSCRIPTION
	Errors       []string
}

// Spend reads the spend settings from the facts.
func (f *Facts) Spend() SpendSettings {
	var s SpendSettings
	num := func(k string) float64 {
		v := f.Get(k, "")
		if v == "" {
			return 0
		}
		x, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsNaN(x) || math.IsInf(x, 0) {
			s.Errors = append(s.Errors, fmt.Sprintf("%s=%q is not a number", k, v))
			return 0
		}
		return x
	}
	intSetting := func(k string) int {
		v := f.Get(k, "")
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			s.Errors = append(s.Errors, fmt.Sprintf("%s=%q is not a whole number", k, v))
			return 0
		}
		return n
	}
	s.Limits.DailyUSD = num("JOBVM_SPEND_LIMIT_DAILY_USD")
	s.Limits.MonthlyUSD = num("JOBVM_SPEND_LIMIT_MONTHLY_USD")
	s.Limits.SoftRatio = num("JOBVM_SPEND_SOFT_PERCENT") / 100
	s.Limits.BudgetStopRatio = num("JOBVM_BUDGET_STOP_PERCENT") / 100
	s.MaxVMs = intSetting("JOBVM_MAX_VMS")
	s.MaxVCPUs = intSetting("JOBVM_MAX_VCPUS")
	owners, err := spend.ParseOwnerLimits(f.Get("JOBVM_SPEND_LIMIT_OWNERS", ""))
	if err != nil {
		s.Errors = append(s.Errors, "JOBVM_SPEND_LIMIT_OWNERS: "+err.Error())
	}
	s.Limits.OwnerMonthlyUSD = owners
	s.PushSA = f.Get("JOBVM_BUDGET_PUSH_SA", "")
	s.Subscription = f.Get("JOBVM_BUDGET_SUBSCRIPTION", "")
	return s
}

// Any tells if a spend setting is set (a limit, a cap or the budget stop).
func (s SpendSettings) Any() bool {
	return s.Limits.On() || s.MaxVMs != 0 || s.MaxVCPUs != 0 || s.PushSA != "" || len(s.Errors) > 0
}

// spendCheck is gcp.spend: the spend settings fit together, and with a
// budget stop, the Pub/Sub push subscription exists and points at the
// controller.
func (c *Checker) spendCheck(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	s := c.F.Spend()
	if !s.Any() {
		return skip("no spend limits, caps or budget stop (Terraform spend_limit_*, max_vms, max_vcpus, budget_amount)")
	}
	problems := append(s.Errors, s.Limits.Problems()...)
	if s.MaxVMs < 0 || s.MaxVCPUs < 0 {
		problems = append(problems, "max_vms and max_vcpus must be 0 or more")
	}
	if len(problems) > 0 {
		r := fail(docsurl.Links("fix the Terraform variables spend_limit_daily_usd, spend_limit_monthly_usd and budget_amount (docs/spend-controls.md), then terraform apply"), "spend settings do not fit together: %s", problems[0])
		r.Items = core.FactItems(provider.Medium, problems...)
		r.Details = problems
		return r
	}
	var details []string
	if s.Limits.On() {
		details = append(details, fmt.Sprintf("limits: daily %.2f USD, monthly %.2f USD, owners %q",
			s.Limits.DailyUSD, s.Limits.MonthlyUSD, spend.FormatOwnerLimits(s.Limits.OwnerMonthlyUSD)))
	}
	if s.MaxVMs > 0 || s.MaxVCPUs > 0 {
		details = append(details, fmt.Sprintf("caps: max_vms %d, max_vcpus %d", s.MaxVMs, s.MaxVCPUs))
	}
	var warns []string
	if s.MaxVCPUs > 0 && s.MaxVCPUs < 2 {
		warns = append(warns, fmt.Sprintf("max_vcpus %d is less than one 2-vCPU job", s.MaxVCPUs))
	}
	if (s.Limits.On() || s.PushSA != "") && c.F.Get("JOBVM_STATE_BUCKET", "") == "" {
		warns = append(warns, "no JOBVM_STATE_BUCKET: each controller instance counts only its own spend and has its own stop state")
	}
	if s.PushSA != "" {
		r, ok := c.budgetSubscription(ctx, s)
		if !ok {
			r.Details = append(details, r.Details...)
			return r
		}
		details = append(details, r.Details...)
	}
	if len(warns) > 0 {
		r := warn(docsurl.Links("check the Terraform variables spend_limit_daily_usd, spend_limit_monthly_usd and budget_amount (docs/spend-controls.md)"), "%s", warns[0])
		r.Items = core.FactItems(provider.Medium, warns...)
		r.Details = append(details, warns...)
		return r
	}
	r := pass("spend settings fit together")
	r.Details = details
	return r
}

// budgetSubscription checks the push subscription of the budget stop.
func (c *Checker) budgetSubscription(ctx context.Context, s SpendSettings) (provider.Result, bool) {
	fix := "terraform apply with budget_amount (needs roles/billing.costsManager on the billing account)"
	if s.Subscription == "" {
		return fail(fix, "JOBVM_BUDGET_PUSH_SA is set, but JOBVM_BUDGET_SUBSCRIPTION is empty"), false
	}
	var sub struct {
		Topic      string `json:"topic"`
		State      string `json:"state"`
		PushConfig struct {
			PushEndpoint string `json:"pushEndpoint"`
			OidcToken    struct {
				ServiceAccountEmail string `json:"serviceAccountEmail"`
				Audience            string `json:"audience"`
			} `json:"oidcToken"`
		} `json:"pushConfig"`
	}
	if err := c.API.Get(ctx, pubsubAPI+s.Subscription, &sub); err != nil {
		if IsNotFound(err) {
			return fail(fix, "the budget push subscription %s does not exist", s.Subscription), false
		}
		return c.apiErr("get the budget push subscription", err), false
	}
	want := strings.TrimRight(c.F.ControllerURL(), "/") + "/budget"
	switch {
	case sub.PushConfig.PushEndpoint == "":
		return fail(fix, "subscription %s is not a push subscription", s.Subscription), false
	case c.F.ControllerURL() != "" && sub.PushConfig.PushEndpoint != want:
		return fail(fix, "subscription %s pushes to %s, not to %s", s.Subscription, sub.PushConfig.PushEndpoint, want), false
	case !strings.EqualFold(sub.PushConfig.OidcToken.ServiceAccountEmail, s.PushSA):
		return fail(fix, "subscription %s signs as %q, but the controller accepts only %s", s.Subscription,
			sub.PushConfig.OidcToken.ServiceAccountEmail, s.PushSA), false
	case sub.State == "RESOURCE_ERROR":
		return fail(fix, "subscription %s is in state RESOURCE_ERROR (topic or permissions)", s.Subscription), false
	}
	r := pass("budget push subscription")
	r.Details = []string{fmt.Sprintf("budget stop: %s -> %s as %s (stop at %.0f%%)", s.Subscription,
		sub.PushConfig.PushEndpoint, s.PushSA, 100*s.Limits.StopRatio())}
	return r, true
}

// GCSState is a provider.StateStore on the state objects of the
// controller (gs://JOBVM_STATE_BUCKET/state/KEY.json) for "jobvm spend".
// It has the same format as providers/gcp.GCSState; it uses the
// credentials of the CLI.
type GCSState struct {
	API    *HTTPAPI
	Bucket string
	Prefix string // "state/"
	Base   string // the API root; empty: https://storage.googleapis.com
}

var _ provider.StateStore = (*GCSState)(nil)

func (g *GCSState) base() string {
	if g.Base != "" {
		return strings.TrimSuffix(g.Base, "/")
	}
	return "https://storage.googleapis.com"
}

// stateMaxBytes is the size limit of one state value, as in
// providers/gcp.
const stateMaxBytes = 1 << 20

// do sends req and reads the answer. When the connection ends before the
// end of the answer, it returns the response, the part that it read and
// the error: the caller must not use the part as a value.
func (g *GCSState) do(req *http.Request) (*http.Response, []byte, error) {
	if g.API.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.API.Token)
		if g.API.QuotaProject != "" {
			req.Header.Set("X-Goog-User-Project", g.API.QuotaProject)
		}
	}
	progress.Say(req.Context(), doing(req.URL.Host))
	resp, err := g.API.Client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, stateMaxBytes+1))
	return resp, b, err
}

// Get implements provider.StateStore.
func (g *GCSState) Get(ctx context.Context, key string) ([]byte, string, error) {
	obj := g.Prefix + key + ".json"
	u := fmt.Sprintf("%s/storage/v1/b/%s/o/%s?alt=media", g.base(), url.PathEscape(g.Bucket), url.PathEscape(obj))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	resp, b, err := g.do(req)
	switch {
	case resp == nil:
		return nil, "", err
	case resp.StatusCode == http.StatusNotFound:
		return nil, "", nil
	case resp.StatusCode/100 != 2:
		return nil, "", fmt.Errorf("read gs://%s/%s: HTTP %d: %s", g.Bucket, obj, resp.StatusCode, firstLine(string(b)))
	case err != nil:
		return nil, "", fmt.Errorf("read gs://%s/%s: %w", g.Bucket, obj, err)
	case len(b) > stateMaxBytes:
		return nil, "", fmt.Errorf("read gs://%s/%s: more than %d bytes", g.Bucket, obj, stateMaxBytes)
	}
	gen := resp.Header.Get("X-Goog-Generation")
	if gen == "" {
		return nil, "", fmt.Errorf("read gs://%s/%s: no generation", g.Bucket, obj)
	}
	return b, gen, nil
}

// ListKeys implements provider.StateLister.
func (g *GCSState) ListKeys(ctx context.Context, prefix string) ([]string, error) {
	return listStateKeys(ctx, g.API, g.base()+"/storage/v1/", g.Bucket, g.Prefix, prefix)
}

// Put implements provider.StateStore.
func (g *GCSState) Put(ctx context.Context, key string, value []byte, version string) error {
	obj := g.Prefix + key + ".json"
	gen := version
	if gen == "" {
		gen = "0"
	}
	q := url.Values{"uploadType": {"media"}, "name": {obj}, "ifGenerationMatch": {gen}}
	u := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?%s", g.base(), url.PathEscape(g.Bucket), q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(value))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	// The status tells the result of a write. With 2xx the bucket has the
	// new value, also when the text of the answer is cut.
	resp, b, err := g.do(req)
	switch {
	case resp == nil:
		return err
	case resp.StatusCode == http.StatusPreconditionFailed:
		return fmt.Errorf("state %s: %w", key, provider.ErrStateConflict)
	case resp.StatusCode/100 != 2:
		return fmt.Errorf("write gs://%s/%s: HTTP %d: %s", g.Bucket, obj, resp.StatusCode, firstLine(string(b)))
	}
	return nil
}

// SpendTarget finds the state store, the environment and the spend
// settings of an install for "jobvm spend".
func SpendTarget(ctx context.Context, api *HTTPAPI, o provider.DoctorOptions) (provider.StateStore, string, SpendSettings, error) {
	f := Discover(ctx, api, o)
	if f.Service == nil {
		return nil, "", SpendSettings{}, fmt.Errorf("controller service %s-controller not found in %s/%s: %v", o.Name, o.Project, o.Region, f.ServiceErr)
	}
	bucket := f.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return nil, "", SpendSettings{}, fmt.Errorf("the controller has no JOBVM_STATE_BUCKET: the spend state is in the memory of each instance")
	}
	st := &GCSState{API: api, Bucket: bucket, Prefix: "state/"}
	return st, f.Get("JOBVM_ENV", "production"), f.Spend(), nil
}
