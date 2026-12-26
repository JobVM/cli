// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The doctor checks gcp.project-records and gcp.paid-logs
// (docs/project-records.md). gcp.project-records reads the state of the
// reads of the controller (the state key projectrecords.StateKey) and the
// roles of the controller account. gcp.paid-logs shows that the paid
// Google logs are off, with their price. Neither check fails: the records
// are data only.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/projectrecords"
	"github.com/jobvm/cli/provider"
)

// dnsAPI is the root of the Cloud DNS API.
const dnsAPI = "https://dns.googleapis.com/dns/v1/"

// recordsRoles are the roles of the controller for the reads.
var recordsRoles = []string{"roles/monitoring.viewer", "roles/recommender.iamViewer"}

const recordsFix = "terraform apply with project_records = true: it grants roles/monitoring.viewer and roles/recommender.iamViewer to the controller and turns on recommender.googleapis.com"

// The cost hint of the paid logs. Prices of Google, read on 2026-11-26:
// https://cloud.google.com/stackdriver/pricing (Cloud Logging) and
// https://cloud.google.com/vpc/network-pricing (network telemetry).
const (
	logPrice     = "Cloud Logging storage 0.50 USD/GiB after the first 50 GiB of the project each month (https://cloud.google.com/stackdriver/pricing)"
	flowLogPrice = "log generation 0.25 USD/GiB for the first 10 TiB (https://cloud.google.com/vpc/network-pricing) plus vended log storage 0.25 USD/GiB"
)

func (c *Checker) projectRecords(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	v := c.F.Get("JOBVM_PROJECT_RECORDS", "")
	if v == "" {
		return skip("the controller has no JOBVM_PROJECT_RECORDS: apply the Terraform module of this version to turn the reads on")
	}
	if on, _ := strconv.ParseBool(v); !on {
		return pass("off (project_records = false): no NAT, disk or IAM records")
	}
	var details []string
	var missing []string
	if p, err := c.projectPolicy(ctx); err != nil {
		details = append(details, readErrs.Line("roles: not checked ("+err.Error()+")"))
	} else {
		have := p.roles("serviceAccount:" + c.F.ControllerSA())
		for _, r := range recordsRoles {
			if !hasRole(have, r) && !(r == "roles/monitoring.viewer" && hasRole(have, "roles/viewer")) {
				missing = append(missing, r)
			}
		}
	}
	if len(missing) > 0 {
		res := warn(recordsFix, "the controller account lacks %s: the reads fail", strings.Join(missing, ", "))
		res.Details = details
		return res
	}
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return warn("apply the Terraform module: it sets JOBVM_STATE_BUCKET",
			"no JOBVM_STATE_BUCKET: each controller instance reads for itself, and the doctor cannot read the state")
	}
	raw, _, err := apiState{API: c.API, Bucket: bucket, Prefix: "state/"}.Get(ctx, projectrecords.StateKey)
	if err != nil {
		res := c.stateErr("project records state", err)
		if res.Status == provider.Fail {
			res.Status = provider.Warn
		}
		return res
	}
	if len(raw) == 0 {
		return warn("wait for the first read (at a janitor tick after the start), then run jobvm doctor again",
			"no read of the project records yet")
	}
	var s projectrecords.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return warn("delete the project records object in the state bucket; the janitor writes it again (gcp.janitor)", "bad project records state: %v", err)
	}
	now := c.now()
	age := now.Sub(s.Updated).Round(time.Minute)
	details = append(details,
		fmt.Sprintf("metrics: %s %s ago, window end %s, %d calls, %d series, %d VMs with records, %d NAT gateways",
			s.Status, age, s.WindowEnd.UTC().Format(time.RFC3339), s.Calls, s.Series, s.VMs, s.Gateways),
		// The read API bills the returned series: 0.50 USD for each
		// million after the first million of the billing account each
		// month (https://cloud.google.com/stackdriver/pricing).
		fmt.Sprintf("read cost: %d series in the reads of the last 24 h, about %d a month; the first 1,000,000 series of the billing account each month are free, then 0.50 USD for each million", s.SeriesDay, 30*s.SeriesDay))
	if s.IAMUpdated.IsZero() {
		details = append(details, "IAM recommendations: no read yet")
	} else {
		details = append(details, fmt.Sprintf("IAM recommendations: %s %s ago, %d for %d runner accounts %s",
			s.IAMStatus, now.Sub(s.IAMUpdated).Round(time.Minute), s.IAMRecs, s.IAMMembers, s.IAMError))
	}
	details = append(details, "Google makes a role recommendation after 90 days of permission use data, and for roles that are not basic roles only with Security Command Center Premium or Enterprise: no recommendation is normal for a new install")
	var res provider.Result
	switch {
	case s.Status == projectrecords.StatusDenied:
		res = warn(recordsFix, "the Cloud Monitoring read was denied %s ago: %s", age, s.Error)
	case s.Status == projectrecords.StatusError:
		res = warn("run gcloud run services logs read NAME-controller --project PROJECT --region REGION and look for \"project records\"", "the last Cloud Monitoring read %s ago failed: %s", age, s.Error)
	case s.Status == projectrecords.StatusIncomplete:
		res = warn("run jobvm events --event project.nat --since 24h to see the known part; the jobs are not affected", "the Cloud Monitoring read %s ago got only a part of the records: %s", age, s.Error)
	case age > 3*projectrecords.DefaultInterval:
		res = warn("check the controller logs for \"project records\" and the janitor schedule (gcp.janitor)",
			"the last read is %s old (interval %s)", age, projectrecords.DefaultInterval)
	case s.IAMStatus == projectrecords.StatusDenied:
		res = warn(recordsFix, "the IAM recommender read was denied: %s", s.IAMError)
	case s.IAMStatus == projectrecords.StatusIncomplete:
		res = warn("run gcloud recommender recommendations list --recommender=google.iam.policy.Recommender --location=global --project=PROJECT to see all recommendations", "the IAM recommender read got only a part of the recommendations: %s", s.IAMError)
	default:
		res = pass("NAT and disk metrics read %s ago (%d VMs with records, %d gateways); %d IAM recommendations", age, s.VMs, s.Gateways, s.IAMRecs)
	}
	res.Details = details
	return res
}

// auditPolicy is the audit part of the project IAM policy.
type auditPolicy struct {
	AuditConfigs []struct {
		Service         string `json:"service"`
		AuditLogConfigs []struct {
			LogType string `json:"logType"`
		} `json:"auditLogConfigs"`
	} `json:"auditConfigs"`
}

// paidLogs tells which paid Google logs are on, with their price. The
// operator decision of 2026-11-26: JobVM keeps them off by default. The
// check never fails: a log is the choice of the customer.
func (c *Checker) paidLogs(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	var on, details []string
	// Data Access audit logs: the auditConfigs of the project policy
	// (log types DATA_READ and DATA_WRITE).
	var ap auditPolicy
	if err := c.API.Post(ctx, crmAPI+"projects/"+c.F.Project+":getIamPolicy", map[string]any{"options": map[string]any{"requestedPolicyVersion": 3}}, &ap); err != nil {
		details = append(details, readErrs.Line("Data Access audit logs: not checked ("+err.Error()+")"))
	} else {
		var svcs []string
		for _, a := range ap.AuditConfigs {
			for _, l := range a.AuditLogConfigs {
				if l.LogType == "DATA_READ" || l.LogType == "DATA_WRITE" {
					svcs = append(svcs, a.Service)
					break
				}
			}
		}
		if len(svcs) > 0 {
			on = append(on, "Data Access audit logs ("+strings.Join(svcs, ", ")+")")
		}
	}
	// VPC Flow Logs: the log config of the runner subnet.
	var sub struct {
		LogConfig *struct {
			Enable bool `json:"enable"`
		} `json:"logConfig"`
	}
	if err := c.API.Get(ctx, computeAPI+c.subnetPath(), &sub); err != nil {
		details = append(details, readErrs.Line("VPC Flow Logs: not checked ("+err.Error()+")"))
	} else if sub.LogConfig != nil && sub.LogConfig.Enable {
		on = append(on, "VPC Flow Logs (the runner subnet)")
	}
	// Cloud DNS query logs: the DNS server policies of the project.
	var pol struct {
		Policies []struct {
			Name          string `json:"name"`
			EnableLogging bool   `json:"enableLogging"`
		} `json:"policies"`
	}
	if err := c.API.Get(ctx, dnsAPI+"projects/"+c.F.Project+"/policies", &pol); err != nil {
		details = append(details, readErrs.Line("Cloud DNS query logs: not checked ("+err.Error()+")"))
	} else {
		for _, p := range pol.Policies {
			if p.EnableLogging {
				on = append(on, "Cloud DNS query logs (policy "+p.Name+")")
			}
		}
	}
	details = append(details,
		"Data Access audit logs: each Google API call of a job (service, method, resource) and the GitHub OIDC token exchanges; "+logPrice,
		"Cloud DNS query logs: the DNS names of each VM, also for jobs with no eBPF plugin; "+logPrice,
		"VPC Flow Logs: bytes, RTT and the Google service of each flow; "+flowLogPrice,
		"JobVM keeps them off (decision of 2026-11-26): the free NAT and disk metrics and the eBPF flow file answer most questions")
	var res provider.Result
	if len(on) == 0 {
		res = pass("the paid Google logs are off (Data Access audit logs, Cloud DNS query logs, VPC Flow Logs); information only, see the details for what each adds and its price")
	} else {
		res = pass("on by the choice of the customer: %s; Google bills them (see the details); JobVM does not read them yet", strings.Join(on, "; "))
	}
	res.Details = details
	return res
}
