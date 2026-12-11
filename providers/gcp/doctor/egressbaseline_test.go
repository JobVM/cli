// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

const egressTopic = "projects/p1/topics/jobvm-egress-alerts"

func TestEgressBaseline(t *testing.T) {
	srv := statusServer(t, 200)
	run := func(f *fakeAPI) provider.Result {
		return runCheck(t, checker(t, f, srv, nil), "gcp.egress-baseline")
	}
	alerts := envItem("JOBVM_EGRESS_ALERT_TOPIC", egressTopic)

	want(t, run(healthy(srv.URL, envItem("JOBVM_EGRESS_BASELINE", "false"))), provider.Pass, "off")
	r := run(healthy(srv.URL))
	want(t, r, provider.Pass, "alerts: off")
	want(t, r, provider.Pass, "no optimizer finding")

	// The topic with a subscription.
	f := healthy(srv.URL, alerts)
	f.set("GET", pubsubAPI+egressTopic, map[string]any{"name": egressTopic})
	f.set("GET", pubsubAPI+egressTopic+"/subscriptions", map[string]any{"subscriptions": []string{"projects/p1/subscriptions/to-chat"}})
	want(t, run(f), provider.Pass, "1 subscriptions")

	// No subscription: nobody reads the alerts.
	f.set("GET", pubsubAPI+egressTopic+"/subscriptions", map[string]any{})
	r = run(f)
	want(t, r, provider.Warn, "has no subscription")
	if r.Fix == "" {
		t.Error("no fix for a topic without a subscription")
	}

	// No subscription, but the e-mail alert policy (egress_alert_email)
	// reads the alerts from the event log.
	const policy = "projects/p1/alertPolicies/123"
	fm := healthy(srv.URL, alerts, envItem("JOBVM_EGRESS_ALERT_POLICY", policy))
	fm.set("GET", pubsubAPI+egressTopic, map[string]any{"name": egressTopic})
	fm.set("GET", pubsubAPI+egressTopic+"/subscriptions", map[string]any{})
	fm.set("GET", monitoringAPI+policy, map[string]any{"name": policy, "enabled": true})
	want(t, run(fm), provider.Pass, "e-mail alert policy 123")
	fm.set("GET", monitoringAPI+policy, map[string]any{"name": policy, "enabled": false})
	want(t, run(fm), provider.Warn, "is turned off")
	fm.set("GET", monitoringAPI+policy, &HTTPError{Code: 404})
	want(t, run(fm), provider.Warn, "does not exist")
	fm.set("GET", monitoringAPI+policy, &HTTPError{Code: 403, Msg: "denied"})
	want(t, run(fm), provider.Pass, "not read")
	fb := healthy(srv.URL, alerts, envItem("JOBVM_EGRESS_ALERT_POLICY", "123"))
	fb.set("GET", pubsubAPI+egressTopic, map[string]any{"name": egressTopic})
	fb.set("GET", pubsubAPI+egressTopic+"/subscriptions", map[string]any{})
	want(t, run(fb), provider.Warn, "is not projects/P/alertPolicies/N")

	// The topic is gone.
	f.set("GET", pubsubAPI+egressTopic, &HTTPError{Code: 404})
	want(t, run(f), provider.Fail, "does not exist")
	f.set("GET", pubsubAPI+egressTopic, &HTTPError{Code: 403, Msg: "denied"})
	want(t, run(f), provider.Skip, "no permission")

	// A bad topic name.
	want(t, run(healthy(srv.URL, envItem("JOBVM_EGRESS_ALERT_TOPIC", "jobvm-egress-alerts"))), provider.Warn, "is not projects/P/topics/T")

	// No flow data by default.
	want(t, run(healthy(srv.URL, envItem("JOBVM_EBPF_PROFILING", "cpu-profile,offcpu"))), provider.Warn, "ebpf_profiling.flows = false")
	want(t, run(healthy(srv.URL, envItem("JOBVM_EBPF_PROFILING", "all"))), provider.Pass, "")
	want(t, run(healthy(srv.URL, envItem("JOBVM_EBPF_DEFAULT", "false"))), provider.Warn, "ebpf_default = false")
}
