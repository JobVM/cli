// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/jobvm/cli/internal/clicmd"
	core "github.com/jobvm/cli/internal/doctor"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// statusReport is the JSON output of jobvm status. The texts of a user
// (job names, labels) are as GitHub gives them.
type statusReport struct {
	Install    string     `json:"install"`
	Project    string     `json:"project"`
	Region     string     `json:"region"`
	ConsoleURL string     `json:"console_url,omitempty"` // "" with no ConsoleErr: the console is off
	ConsoleErr string     `json:"console_error,omitempty"`
	VMs        []statusVM `json:"vms"`
	VMsError   string     `json:"vms_error,omitempty"`
	// VMsSilentZones: the zones that gave no answer. VMs has no VM of them.
	VMsSilentZones []string        `json:"vms_silent_zones,omitempty"`
	Tasks          []statusTask    `json:"tasks"`
	TasksError     string          `json:"tasks_error,omitempty"`
	Queued         []statusRepoJob `json:"queued_jobs"` // one for each --repo
	QueuedError    string          `json:"queued_jobs_error,omitempty"`
}

type statusVM struct {
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Kind        string    `json:"kind"` // runner or pool
	Repo        string    `json:"repo,omitempty"`
	Workflow    string    `json:"workflow,omitempty"`
	MachineType string    `json:"machine_type"`
	Spot        bool      `json:"spot"`
	Zone        string    `json:"zone"`
	Created     time.Time `json:"created_at"`
}

type statusTask struct {
	Name    string    `json:"name"`
	Tries   int       `json:"tries"`
	Created time.Time `json:"created_at"`
}

type statusRepoJob struct {
	Repo  string      `json:"repo"`
	Error string      `json:"error,omitempty"`
	Jobs  []statusJob `json:"jobs"`
}

type statusJob struct {
	ID      int64     `json:"id"`
	Name    string    `json:"name"`
	Labels  []string  `json:"labels"`
	Created time.Time `json:"created_at"`
}

// readStatus is the state of an install for --json.
func readStatus(ctx context.Context, api gcpdoctor.API, gh *core.GH, token string, c common) (*statusReport, error) {
	return statusOf(ctx, api, gh, token, c, io.Discard, time.Now())
}

// printConsole prints the address of the console and how to sign in. It
// returns the address, or "" when the console is off. notRead is the
// reason when the controller service cannot be read: then the state of the
// console is not known.
func printConsole(out io.Writer, f *gcpdoctor.Facts) (url, notRead string) {
	if f.Service == nil {
		notRead = fmt.Sprintf("controller service %s: %v", f.ServiceName(), f.ServiceErr)
		fmt.Fprintf(out, "Console: not read (%s)\n", notRead)
		return "", notRead
	}
	page, signIn := f.ConsolePage()
	if page == "" {
		fmt.Fprintln(out, "Console: off. To turn it on: enable_console = true in main.tf, then apply")
		return "", ""
	}
	fmt.Fprintf(out, "Console: %s\n  log in: %s. To open it: %s\n", page, signIn,
		clicmd.Install{Project: f.Project, Region: f.Region, Name: f.Name}.Text("jobvm console"))
	return page, ""
}
