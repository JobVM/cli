// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

import (
	"fmt"
	"strings"
)

// The parity table: each page and each action of the console has a command
// of the CLI and an MCP tool, or a reason. It is the source of the table in
// docs/cli.md ("Console, CLI and MCP"). To change it, edit Parity and run
// "go generate ./internal/consoleapi" in controller/.
//
// The tests fail for a route of the console with no row (internal/console,
// TestParityRoutes), and for a command or a tool that does not exist, or a
// command that shows install data and has no row (cmd/jobvm,
// TestParityCommands).

//go:generate go test -run TestParityDocs -update .

// Row is one feature.
type Row struct {
	Feature string
	// Routes are the pages and the forms ("GET /console/jobs"). The routes
	// of the JSON API are not here: API has their names.
	Routes []string
	API    []string // names of Specs
	CLI    []string // commands without "jobvm": "jobs show"
	MCP    []string // tools
	// Why tells why a face does not have the feature. A row with no route,
	// no command or no tool must have it.
	Why string
}

// Parity is the table. Put a new row next to the rows of the same subject.
var Parity = []Row{
	{Feature: "Overview", Routes: []string{"GET /console"}, API: []string{"overview"}, CLI: []string{"overview"}, MCP: []string{"get_overview"}},
	{Feature: "VMs that run now", CLI: []string{"status"},
		Why: "The command reads the VMs of the cloud and the queue of GitHub with the rights of the user. The page Jobs and the tool list_jobs show the jobs that wait and run."},
	{Feature: "List of the jobs", Routes: []string{"GET /console/jobs", "GET /console/jobs.csv"}, API: []string{"jobs"}, CLI: []string{"jobs"}, MCP: []string{"list_jobs"}},
	{Feature: "One job", Routes: []string{"GET /console/job/{id}"}, API: []string{"job"}, CLI: []string{"jobs show"}, MCP: []string{"get_job"}},
	{Feature: "Repositories", Routes: []string{"GET /console/repos", "GET /console/repo"}, API: []string{"repos", "repo"}, CLI: []string{"repos", "repos show"}, MCP: []string{"get_repos"}},
	{Feature: "Re-run of a failed job", Routes: []string{"GET /console/job/{id}/rerun", "POST /console/job/{id}/rerun"}, API: []string{"rerun"}, CLI: []string{"jobs rerun"}, MCP: []string{"get_operations", "rerun_jobs"},
		Why: "The change needs console_actions = true, and the tool also needs the scope operate."},
	{Feature: "Agent log of a job", CLI: []string{"logs"},
		Why: "The raw lines of a job log can have a secret. Only the CLI reads them, with the rights of the user. The page and the tool show the cause and the next step."},
	{Feature: "Flame graph", Routes: []string{"GET /console/job/{id}/flame"},
		Why: "It is a picture of a profile file in your bucket. go tool pprof reads the same file."},
	{Feature: "Start time and failures", Routes: []string{"GET /console/timeline"}, API: []string{"timeline"}, CLI: []string{"timeline"}, MCP: []string{"get_performance"}},
	{Feature: "Decision events", Routes: []string{"GET /console/events"}, API: []string{"events"}, CLI: []string{"events"}, MCP: []string{"query_events"}},
	{Feature: "VM sizes", Routes: []string{"GET /console/rightsize"}, API: []string{"sizes"}, CLI: []string{"rightsize"}, MCP: []string{"get_performance"}},
	{Feature: "Cache health", Routes: []string{"GET /console/cache"}, API: []string{"cache"}, CLI: []string{"cache report"}, MCP: []string{"get_performance"}},
	{Feature: "Optimizer findings", Routes: []string{"GET /console/optimize", "GET /console/optimize/{id}", "POST /console/api/optimize/v1/{tool}"},
		CLI: []string{"optimize", "optimize list", "optimize show"}, MCP: []string{"list_findings", "get_finding", "query_jobs", "get_workflow_file", "propose_change"}},
	{Feature: "Status of a finding", Routes: []string{"POST /console/optimize/{id}/status"}, CLI: []string{"optimize accept", "optimize dismiss", "optimize fixed", "optimize reopen"},
		Why: "A person decides about a finding. An agent can only propose a change."},
	{Feature: "Draft pull request of a finding", Routes: []string{"POST /console/optimize/{id}/pr"}, CLI: []string{"optimize pr"},
		Why: "A person opens the pull request. No tool writes to GitHub."},
	{Feature: "Insights report", Routes: []string{"GET /console/api/insights/findings"}, CLI: []string{"insights"},
		Why: "The report reads BigQuery with the rights of the user. The page Findings and the tool list_findings show the same findings."},
	{Feature: "Checks", Routes: []string{"GET /console/doctor", "GET /console/doctor.json"}, API: []string{"checks"}, CLI: []string{"doctor"}, MCP: []string{"get_health"}},
	{Feature: "New run of the checks or of the rules", Routes: []string{"POST /console/run/{what}"}, API: []string{"checks"}, CLI: []string{"doctor"}, MCP: []string{"get_health"},
		Why: "The command and the tool (refresh = true) run only the checks again. The rules run on a schedule, and only a page starts them before that time."},
	{Feature: "Connection to GitHub", Routes: []string{"GET /console/github"}, API: []string{"github"}, CLI: []string{"github", "doctor --stage github"}, MCP: []string{"get_health"}},
	{Feature: "Quotas", Routes: []string{"GET /console/quotas"}, API: []string{"quotas"}, CLI: []string{"quota plan", "quota status"}, MCP: []string{"get_capacity"}},
	{Feature: "Fleet", Routes: []string{"GET /console/fleet"}, API: []string{"fleet"}, CLI: []string{"fleet"}, MCP: []string{"get_capacity"}},
	{Feature: "Settings", Routes: []string{"GET /console/settings"}, API: []string{"settings"}, CLI: []string{"settings"}, MCP: []string{"get_install"}},
	{Feature: "Quota request", CLI: []string{"quota request"},
		Why: "The request goes to Google with the name and the rights of the user. The page shows the command."},
	{Feature: "Spot capacity", Routes: []string{"GET /console/capacity", "GET /console/capacity.json"}, API: []string{"capacity"}, CLI: []string{"capacity"}, MCP: []string{"get_capacity"}},
	{Feature: "Cost", Routes: []string{"GET /console/cost", "GET /console/cost.csv"}, API: []string{"cost"}, CLI: []string{"cost report", "cost"}, MCP: []string{"get_cost"}},
	{Feature: "Trends", Routes: []string{"GET /console/trends"}, API: []string{"trends"}, CLI: []string{"trends"}, MCP: []string{"get_cost"}},
	{Feature: "Spend limits", Routes: []string{"GET /console/cost"}, API: []string{"cost"}, CLI: []string{"spend status", "cost report"}, MCP: []string{"get_cost"}},
	{Feature: "End of a budget stop", CLI: []string{"spend resume"},
		Why: "It lets new jobs cost money again. A person does it with own rights in the cloud. The page shows the command."},
	{Feature: "Real cost and price list", CLI: []string{"prices"},
		Why: "The real cost needs the rights of a user on the billing export (jobvm cost --real). The price list is in the CLI."},
	{Feature: "Pause, drain and resume", Routes: []string{"GET /console/control", "GET /console/control/confirm", "POST /console/control/set"}, API: []string{"control"},
		CLI: []string{"control status", "control set-mode"}, MCP: []string{"get_operations", "set_mode"},
		Why: "The change needs console_actions = true, and the tool also needs the scope operate. The command writes the mode with your cloud credentials, so it works also when the controller or the setting is off."},
	{Feature: "Change markers", Routes: []string{"GET /console/markers", "GET /console/markers/{id}", "POST /console/markers", "POST /console/markers/{id}/{do}"}, API: []string{"markers", "marker"},
		CLI: []string{"markers list", "markers show", "markers add", "markers remove", "markers ignore", "markers use"}, MCP: []string{"get_change_markers", "change_marker"},
		Why: "The tool that changes a marker needs the scope operate."},
	{Feature: "Audit: who changed something", Routes: []string{"GET /console/audit"}, API: []string{"audit"}, CLI: []string{"audit"}, MCP: []string{"get_operations"}},
	{Feature: "Alerts", Routes: []string{"GET /console/alerts"}, API: []string{"alerts"}, CLI: []string{"alerts"}, MCP: []string{"get_health"}},
	{Feature: "Weekly report", Routes: []string{"GET /console/week"}, API: []string{"week"}, CLI: []string{"report"}, MCP: []string{"get_performance"}},
	{Feature: "Version and license", Routes: []string{"GET /console/install"}, API: []string{"install", "license"}, CLI: []string{"version", "license status"}, MCP: []string{"get_install"}},
	{Feature: "Jobs of this month", Routes: []string{"GET /console/install"}, API: []string{"license"}, CLI: []string{"usage"}, MCP: []string{"get_install"}},
	{Feature: "Jobs of each month", CLI: []string{"usage"},
		Why: "The page and the tool have the current month and the limit. Only the CLI has the older months."},
	{Feature: "License code", CLI: []string{"license extend", "license install"},
		Why: "It is a step of the purchase, and the code is a secret."},
	{Feature: "Vendor telemetry", Routes: []string{"GET /console/telemetry"}, API: []string{"telemetry"}, CLI: []string{"telemetry show", "telemetry history"}, MCP: []string{"get_install"}},
	{Feature: "GitHub App setup", Routes: []string{"GET /console/onboarding"}, CLI: []string{"doctor --stage first-job"},
		Why: "It is a step of the install, and GitHub needs a person in a browser."},
	{Feature: "Sign in", Routes: []string{"GET /console/login", "POST /console/login", "POST /console/logout", "POST /console/login/passkey/options", "POST /console/login/passkey"}, CLI: []string{"console"},
		Why: "Only a browser signs in. The command opens the page in the browser, and it never sends the token to the page. The CLI and the MCP server use the console token with the rights of the user."},
	{Feature: "Passkeys", Routes: []string{"GET /console/passkeys", "GET /console/passkeys/offer", "POST /console/passkeys/options", "POST /console/passkeys", "POST /console/passkeys/delete", "POST /console/passkeys/later"},
		Why: "A passkey is in the device of a person, and only a browser can make one."},
}

// NotInstallData are the commands that show no data of an install: they
// install, change files or run without an install. They have no row.
var NotInstallData = map[string]string{
	"apply":         "it changes the install with the Terraform state and the rights of the user; the controller has neither",
	"attest verify": "it checks a file, offline",
	"init":          "it writes files",
	"install":       "it installs",
	"mcp":           "it is the MCP server",
	"migrate":       "it changes workflow files",
	"setup gitlab":  "it is a step of the install",
	"uninstall":     "it is a step of the removal",
	"upgrade":       "it is a step of an upgrade",
}

// Markdown is the table for the docs, with the reasons below it.
func Markdown() string {
	var b strings.Builder
	code := func(prefix string, xs []string) string {
		if len(xs) == 0 {
			return "-"
		}
		out := make([]string, len(xs))
		for i, x := range xs {
			out[i] = "`" + prefix + x + "`"
		}
		return strings.Join(out, ", ")
	}
	b.WriteString("| Feature | Console | CLI | MCP tool |\n|---|---|---|---|\n")
	n := 0
	var notes []string
	for _, r := range Parity {
		var paths []string
		for _, p := range r.Routes {
			paths = append(paths, strings.TrimPrefix(p, "GET "))
		}
		name := r.Feature
		if r.Why != "" {
			n++
			name += fmt.Sprintf(" (%d)", n)
			notes = append(notes, fmt.Sprintf("%d. %s: %s", n, r.Feature, r.Why))
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", name, code("", paths), code("jobvm ", r.CLI), code("", r.MCP))
	}
	b.WriteString("\n" + strings.Join(notes, "\n") + "\n")
	return b.String()
}
