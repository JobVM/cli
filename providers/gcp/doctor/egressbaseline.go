// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.egress-baseline: the egress baseline rule and its alerts (Terraform
// egress_baseline; docs/egress-baseline.md). The data is the flow part of
// the job profile (ebpf_default and ebpf_profiling.flows). The finding
// needs enable_console. With alerts, the controller publishes to the
// Pub/Sub topic of JOBVM_EGRESS_ALERT_TOPIC. Pub/Sub drops a message
// after 7 days when no subscription takes it. A reader of the alerts is
// a subscription of the topic (egress_alert_push_endpoint makes one), or
// the e-mail alert policy of JOBVM_EGRESS_ALERT_POLICY
// (egress_alert_email), which reads the event log and not the topic.
//
// Reads (only with alerts): one topics.get, one list of the
// subscriptions of the topic, and one alertPolicies.get when the topic
// has no subscription and JOBVM_EGRESS_ALERT_POLICY is set.
//
// PASS: the rule is off, or on with its data, and the alerts have a
// reader. WARN: no flow data by default, a topic name that is not valid,
// no reader, or an e-mail policy that is gone or turned off. FAIL: the
// topic does not exist.

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

var (
	topicRe       = regexp.MustCompile(`^projects/[^/]+/topics/[^/]+$`)
	alertPolicyRe = regexp.MustCompile(`^projects/[^/]+/alertPolicies/[^/]+$`)
)

const monitoringAPI = "https://monitoring.googleapis.com/v3/"

func (c *Checker) egressBaseline(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	if on, _ := c.boolEnv("JOBVM_EGRESS_BASELINE", true); !on {
		return pass("off (egress_baseline.enabled = false)")
	}
	details := []string{fmt.Sprintf("baseline: the newest %s successful default-branch runs; cold start %s runs",
		c.F.Get("JOBVM_EGRESS_BASELINE_RUNS", "20"), c.F.Get("JOBVM_EGRESS_BASELINE_MIN_RUNS", "5"))}
	r := pass("on (egress_baseline.enabled = true)")
	var warns []string
	worse := func(fix, line string) {
		r.Status = core.Worse(r.Status, provider.Warn)
		warns = append(warns, line)
		r.Items = append(r.Items, core.FactItem(provider.Low, line))
		r.Steps = core.AddStep(r.Steps, fix)
		if r.Fix == "" {
			r.Fix = fix
		}
	}
	if on, _ := c.boolEnv("JOBVM_EBPF_DEFAULT", true); !on {
		worse("set ebpf_default = true, or accept that only jobs with the eBPF plugin count",
			"ebpf_default = false: only jobs that ask for the eBPF plugin have flow data")
	}
	if parts, set := c.F.Env["JOBVM_EBPF_PROFILING"]; set && !profileHas(parts, "flows") {
		worse("set ebpf_profiling.flows = true and terraform apply",
			"ebpf_profiling.flows = false: only jobs with extras=flows have flow data")
	}
	if c.F.Get("JOBVM_CONSOLE", "") != "true" {
		details = append(details, "enable_console = false: no optimizer finding egress_baseline (the alerts do not need the console)")
	}
	topic := c.F.Get("JOBVM_EGRESS_ALERT_TOPIC", "")
	switch {
	case topic == "":
		details = append(details, "alerts: off (no JOBVM_EGRESS_ALERT_TOPIC)")
	case !topicRe.MatchString(topic):
		worse("terraform apply (egress_baseline.alerts)", fmt.Sprintf("JOBVM_EGRESS_ALERT_TOPIC %q is not projects/P/topics/T: the controller sends no alert", topic))
	default:
		if err := c.API.Get(ctx, pubsubAPI+topic, &map[string]any{}); err != nil {
			if IsNotFound(err) {
				r = fail("terraform apply (egress_baseline.alerts makes the topic)", "the alert topic %s does not exist: each alert fails", lastPart(topic))
				r.Details = details
				return r
			}
			d := c.apiErr("get topic "+lastPart(topic), err)
			d.Details = details
			return d
		}
		var subs struct {
			Subscriptions []string `json:"subscriptions"`
		}
		if err := c.API.Get(ctx, pubsubAPI+topic+"/subscriptions", &subs); err != nil {
			details = append(details, readErrs.Line("list subscriptions: "+core.Trunc(err.Error(), 80)))
		} else if len(subs.Subscriptions) == 0 {
			policy := c.F.Get("JOBVM_EGRESS_ALERT_POLICY", "")
			if policy == "" {
				worse("set egress_alert_email or egress_alert_push_endpoint and terraform apply, or add a subscription to "+topic,
					fmt.Sprintf("alerts: the topic %s has no subscription and no e-mail policy is set: Pub/Sub drops each alert after 7 days, and nobody reads it", lastPart(topic)))
			} else if line, bad := c.egressPolicy(ctx, policy); bad {
				worse("terraform apply (egress_alert_email)", line)
			} else {
				details = append(details, line)
			}
		} else {
			details = append(details, fmt.Sprintf("alerts: topic %s, %d subscriptions", lastPart(topic), len(subs.Subscriptions)))
		}
	}
	if len(warns) > 0 {
		r.Reason = strings.Join(warns, "; ")
	}
	r.Details = details
	return r
}

// egressPolicy reads the e-mail alert policy of egress_alert_email. bad
// is true when the policy cannot send an alert: the name is not valid,
// the policy does not exist, or it is turned off. A read error other
// than 404 is not bad: the doctor cannot tell.
func (c *Checker) egressPolicy(ctx context.Context, name string) (line string, bad bool) {
	if !alertPolicyRe.MatchString(name) {
		return fmt.Sprintf("alerts: JOBVM_EGRESS_ALERT_POLICY %q is not projects/P/alertPolicies/N", name), true
	}
	var p struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.API.Get(ctx, monitoringAPI+name, &p); err != nil {
		if IsNotFound(err) {
			return "alerts: the topic has no subscription, and the e-mail alert policy " + lastPart(name) + " does not exist: nobody reads the alerts", true
		}
		return "alerts: e-mail alert policy " + lastPart(name) + " (not read: " + core.Trunc(err.Error(), 80) + ")", false
	}
	if p.Enabled != nil && !*p.Enabled {
		return "alerts: the topic has no subscription, and the e-mail alert policy " + lastPart(name) + " is turned off: nobody reads the alerts", true
	}
	return "alerts: e-mail alert policy " + lastPart(name) + " (no subscription on the topic)", false
}

// profileHas tells if the list of JOBVM_EBPF_PROFILING has the part ("all"
// has each part).
func profileHas(list, part string) bool {
	for _, p := range strings.Split(list, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == part || p == "all" {
			return true
		}
	}
	return false
}
