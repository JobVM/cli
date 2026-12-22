// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The end of "jobvm logs JOB": the reason of a job that waits and the next
// step. The controller lines give it (events.Explain). When they do not,
// the labels of the job on GitHub do: a job for another install, or a job
// with no JobVM label, can have no line at all.

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/textcut"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// jobReader reads a job from GitHub with the token of the operator.
type jobReader func(ctx context.Context, installHost, jobURL string) (*core.Job, error)

// githubJob is the jobReader of the CLI. It sends the token only to the
// GitHub host of the install or of the operator (githubToken), never to a
// host that only the job address names.
func githubJob(ctx context.Context, installHost, jobURL string) (*core.Job, error) {
	u, err := url.Parse(jobURL)
	if err != nil {
		return nil, err
	}
	m := reJobURL.FindStringSubmatch(jobURL)
	if m == nil {
		return nil, fmt.Errorf("not a job address")
	}
	h, err := cliHost(installHost)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(u.Host, h.Name()) {
		return nil, fmt.Errorf("the job is on %s, and the GitHub host of the install is %s", u.Host, h.Name())
	}
	token := githubToken(ctx, h)
	if token == "" {
		return nil, fmt.Errorf("no GitHub token: export GITHUB_TOKEN or run gh auth login")
	}
	var j core.Job
	if _, err := cliGH(h).Get(ctx, token, "/repos/"+m[1]+"/actions/jobs/"+m[3], &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// scaleSetClause finds the refusals of a runner scale set: these lines
// have the run, not the job.
func scaleSetClause(runID string) string {
	if n, err := strconv.ParseInt(runID, 10, 64); err != nil || n <= 0 {
		return ""
	}
	return fmt.Sprintf(` OR (jsonPayload.run=%s AND jsonPayload.message:"scaleset:")`, runID)
}

type whyInput struct {
	arg, url string // the job ID or the VM name; the job address, or ""
	vmLines  int
	ctl      []gcpdoctor.LogEntry // newest first
	readJob  jobReader
}

// useInstallLabels makes the CLI read the labels as the controller of the
// install does: the plain labels, and the RunsOn labels (off by default).
func useInstallLabels(l *provider.LabelSettings) {
	if l == nil {
		return
	}
	on, _ := strconv.ParseBool(l.RunsOn)
	labels.SetRunsOn(on)
	plain, _ := labels.ParsePlainLabels(l.Plain) // the controller refuses a bad value at its start
	labels.SetPlainLabels(plain)
}

func printWhy(ctx context.Context, api gcpdoctor.API, c common, in whyInput, out io.Writer) {
	show := func(w events.Why) {
		fmt.Fprintf(out, "%s\nnext step: %s\n", w.Line(), c.cmd(w.Next))
	}
	if len(in.ctl) > 0 {
		if w, ok := gcpdoctor.ExplainLines(readOrigin(ctx, api, c), in.ctl); ok {
			show(w)
			return
		}
	}
	if in.vmLines+len(in.ctl) > 0 {
		return // the lines of a job that ran, or lines with no known reason
	}
	f := gcpdoctor.Discover(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
	if noInstall(f) {
		fmt.Fprintf(out, "no line of %s: %v\n", in.arg, noService(f, c))
	}
	useInstallLabels(f.Labels())
	if in.url != "" && in.readJob != nil {
		j, err := in.readJob(ctx, f.Get("JOBVM_GITHUB_HOST", ""), in.url)
		switch {
		case err != nil:
			fmt.Fprintf(out, "the labels of the job are not known: %s\n", core.Trunc(textcut.Printable(err.Error()), 200))
		case !j.IsJobVM():
			show(events.WhyLabel(strings.Join(j.Labels, ", ")))
			return
		case f.Service != nil && !core.JobOfEnv(*j, f.Get("JOBVM_ENV", "")):
			w, _ := core.Ignored(*j, f.Get("JOBVM_ENV", ""))
			show(w)
			return
		case j.Status != "" && j.Status != "queued":
			fmt.Fprintf(out, "GitHub: the job is %s now\n", core.Trunc(textcut.Printable(j.Status), 20))
		}
	}
	if noInstall(f) {
		return
	}
	fmt.Fprintf(out, docsurl.Links("no line of %s: JobVM did not get this job, or the job is older than --since. Check the job ID (the number after /job/ in the address of the job page), --project and --name. "+
		"Then see if GitHub sends the jobs to JobVM: jobvm doctor --project %s --region %s --name %s --stage github --repo OWNER/REPO. See docs/troubleshooting.md\n"),
		in.arg, core.ShellQuote(c.project), core.ShellQuote(c.region), core.ShellQuote(c.name))
}
