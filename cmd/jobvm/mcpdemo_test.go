// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

// demoResults are results of the tools for a look at the MCP App. The values
// are invented; the keys are the ones of the console API.
func demoResults(tool string, args json.RawMessage) any {
	in := struct {
		Days      int    `json:"days"`
		SinceDays int    `json:"since_days"`
		State     string `json:"state"`
	}{}
	_ = json.Unmarshal(args, &in)
	days := max(in.Days, in.SinceDays)
	if days == 0 {
		days = 14
	}
	type m = map[string]any
	base := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	day := func(i int) string { return base.AddDate(0, 0, i-days+1).Format("2006-01-02") }
	wave := func(i int, lo, amp float64) float64 {
		wd := base.AddDate(0, 0, i-days+1).Weekday()
		if wd == time.Saturday || wd == time.Sunday {
			return lo * 0.3
		}
		return lo + amp*float64((i*7)%5)/4
	}
	switch tool {
	case "get_cost":
		var daily []m
		sum := 0.0
		for i := range days {
			v := wave(i, 11, 8)
			sum += v
			daily = append(daily, m{"day": day(i), "usd": v, "jobs": int(v * 9)})
		}
		daily = append(daily, m{"day": base.AddDate(0, 0, 1).Format("2006-01-02"), "usd": 4.1, "jobs": 40, "open": true})
		g := func(k string, share, change float64, why string) m {
			return m{"key": k, "usd": sum * share, "jobs": int(sum * share * 9), "change_usd": change, "why": why}
		}
		return m{"days": days, "by": "workflow", "total": m{"key": "total", "usd": sum, "jobs": int(sum * 9), "vm_hours": sum * 14, "change_usd": sum * 0.18}, "today": m{"usd": 4.1, "jobs": 40, "open": true},
			"causes":       []m{g("acme/api integration.yml", 0.42, sum*0.15, "longer jobs"), g("acme/web e2e.yml", 0.2, sum*0.05, "more jobs"), g("acme/web ci.yml", 0.17, -sum*0.02, "price per hour")},
			"groups":       []m{g("acme/api integration.yml", 0.42, sum*0.15, "longer jobs"), g("acme/web e2e.yml", 0.2, sum*0.05, "more jobs"), g("acme/web ci.yml", 0.17, -sum*0.02, "price per hour"), g("acme/api release.yml", 0.12, 0, ""), g("acme/tools a-workflow-with-a-very-long-file-name-that-must-wrap-on-a-phone.yml", 0.09, 0, "")},
			"groups_total": 5, "daily": daily, "spend": m{"state": "ok"}, "not_in_estimate": []string{"network", "NAT", "controller"}}
	case "get_trends":
		var daily []m
		for i := range days {
			s := m{"day": day(i), "jobs": 120, "started": 120, "start_p50_seconds": 19 + float64(i%4), "start_p95_seconds": wave(i, 48, 30), "ran": 120, "run_p50_seconds": 210 + float64(i*4), "run_p95_seconds": 520 + float64((i*37)%90), "failed_percent": 3 + float64(i%5), "spot_vms": 90, "preempted_percent": float64(i%3) / 2}
			if i == days/2 {
				s = m{"day": day(i), "no_jobs": true, "no_failures": true, "no_preempted": true}
			}
			daily = append(daily, s)
		}
		return m{"days": days, "daily": daily,
			"now":    m{"jobs": 1680, "started": 1680, "start_p50_seconds": 21, "start_p95_seconds": 66, "ran": 1680, "run_p50_seconds": 238, "run_p95_seconds": 560, "failed": 84, "failed_percent": 5},
			"before": m{"jobs": 1500, "started": 1500, "start_p50_seconds": 24, "ran": 1500, "run_p50_seconds": 212, "failed": 60, "failed_percent": 4}}
	case "get_fleet":
		var vms []m
		for i := range 9 {
			vms = append(vms, m{"name": fmt.Sprintf("jobvm-%d", 1000+i), "repo": []string{"acme/api", "acme/web"}[i%2], "job": []string{"integration (postgres)", "e2e", "lint"}[i%3], "zone": "us-central1-" + string("abc"[i%3]), "machine_type": []string{"n2d-standard-2", "n2d-standard-4", "c4-highcpu-8"}[(i*i)%3],
				"provisioning": []string{"spot", "spot", "on-demand"}[i%3], "state": []string{"Runs", "Runs", "Starts"}[i%3], "created": base.Add(-time.Duration(i*4+1) * time.Minute)})
		}
		return m{"read_at": base, "install": m{"vms": 9, "max_vms": 20}, "fleets": []m{{"name": "gpu", "vms": 1, "max_vms": 2}, {"name": "large", "vms": 3, "max_vms": 0}}, "jobs_waiting": 0, "vms": vms, "warm_pools": []m{{"name": "small", "ready": 2, "size_now": 3}}, "labels": m{}}
	case "list_jobs":
		var jobs []m
		for i := range 8 {
			jobs = append(jobs, m{"job_id": fmt.Sprint(48120000 + i), "repo": "acme/api", "workflow": "ci", "name": []string{"test (shard 1)", "integration", "<img src=x onerror=alert(1)>"}[i%3], "state": "failed", "result": "Failed", "why": []string{"The memory was full.", "A step gave an error.", "The cloud stopped the spot VM."}[i%3], "start_ms": 18000 + i*900, "run_ms": 90000 + i*47000, "slow": i == 5, "normal_ms": 140000})
		}
		st := in.State
		if st == "" {
			st = "all"
		}
		return m{"view": st, "days": 1, "counts": m{"waiting": 2, "running": 5, "failed": 8, "slow": 1, "all": 214, "cancelled": 6}, "total": 8, "jobs": jobs, "refreshing": true}
	case "get_job":
		return m{"job_id": "48120001", "state": "failed", "failed": true, "result": "Failed after 4 min 12 s.", "cause": "The memory was full: the kernel stopped a process.", "next_step": "Use a VM with 16 GiB of memory.", "repo": "acme/api", "workflow": "ci", "name": "integration",
			"numbers": []m{{"name": "Start time", "value": "21 s"}, {"name": "Run time", "value": "4 min 12 s"}, {"name": "Cost", "value": "0.012 USD"}}, "machine": []m{{"name": "Machine type", "value": "n2d-standard-2 (spot)"}},
			"phases": []m{{"phase": "webhook_to_launch", "ms": 900}, {"phase": "vm_create", "ms": 4100}, {"phase": "vm_boot", "ms": 9800}, {"phase": "runner_start", "ms": 6200}, {"phase": "job", "ms": 252000}},
			"steps":  []m{{"name": "actions/checkout", "time": "3 s", "exit_code": "0", "memory_peak_mib": 210, "cpu": "40 %"}, {"name": "go test ./...", "time": "3 min 58 s", "exit_code": "137", "memory_peak_mib": 7912, "cpu": "96 %", "longest": true}}}
	case "list_findings":
		f := func(id, title, repo string, usd, mins float64, basis string) m {
			return m{"id": id, "title": title, "status": "new", "scope": m{"repo": repo}, "saving": m{"usd_30d": usd, "minutes_30d": mins, "basis": basis}}
		}
		return m{"total": 4, "findings": []m{f("f-1a2b", "integration uses 2.1 of 16 GiB: a smaller VM is enough", "acme/api", 61.2, 0, "measured"), f("f-3c4d", "The cache of e2e misses in 71 % of the runs", "acme/web", 24.8, 1210, "estimate"), f("f-5e6f", "Old runs of a branch are not cancelled", "acme/web", 9.3, 640, "upper_bound"), f("f-7a8b", "lint has no cache", "acme/api", 0, 0, "no_data")}}
	case "query_jobs":
		var jobs []m
		for i := range days * 4 {
			if i%9 == 8 {
				continue
			}
			jobs = append(jobs, m{"job_id": fmt.Sprint(100 + i), "workflow": "ci", "job_name": "integration", "conclusion": "success", "ended": base.Add(-time.Duration(i*6) * time.Hour), "job_ms": 200000 + (i*31000)%90000, "queue_ms": 15000 + (i*7000)%20000, "machine_type": "n2d-standard-4"})
		}
		return m{"truncated": false, "jobs": jobs}
	case "doctor":
		return m{"summary": m{"pass": 31, "warn": 1, "fail": 1, "skip": 2}, "next_step": "Request more quota.", "checks": []m{{"id": "gcp.tasks", "title": "Task queue", "status": "PASS", "reason": "ok"}, {"id": "gcp.quota", "title": "Quota", "status": "FAIL", "reason": "N2D-CPUS us-central1 is full", "fix": "jobvm quota request --project PROJECT --region REGION"}, {"id": "gcp.vms", "title": "VMs", "status": "WARN", "reason": "1 VM is older than its job", "fix": "Wait 10 minutes."}}}
	}
	return m{"tool": tool, "rows": []m{{"name": "a", "value": 1}, {"name": "b", "value": 2}}}
}

// TestServeMCPDemo serves invented results on stdin and stdout, for a look at
// the MCP App in a host page:
//
//	JOBVM_MCP_DEMO=1 go test ./cmd/jobvm -run TestServeMCPDemo
func TestServeMCPDemo(t *testing.T) {
	if os.Getenv("JOBVM_MCP_DEMO") == "" {
		t.Skip("set JOBVM_MCP_DEMO=1 to serve")
	}
	s := &mcpServer{Version: "demo", Call: func(_ context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
		if tool == "bad" {
			return nil, toolErr("internal", "the console did not answer")
		}
		return json.Marshal(map[string]any{"tool": tool, "suspicious_content": tool == "list_jobs", "data": demoResults(tool, args)})
	}}
	sk, err := loadSkills(skillsFS)
	if err != nil {
		t.Fatal(err)
	}
	s.Ext = &mcpExt{Skills: sk}
	_ = s.Serve(context.Background(), os.Stdin, os.Stdout)
}
