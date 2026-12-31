// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/plural"
	"github.com/jobvm/cli/internal/span30"
	"github.com/jobvm/cli/internal/textcut"
)

var optimizeUsage = docsurl.Links(`usage: jobvm optimize [list] --project P [--name jobvm] [--repo owner/name] [--status S] [--sort usd] [--all] [--small] [--ignore-markers all|ID,ID] [--json] [--console-url URL]
       jobvm optimize show ID --project P [--ignore-markers all|ID,ID] [--json]
       jobvm optimize accept|dismiss|fixed|reopen ID --project P [--reason TEXT] [--no-marker]
       jobvm optimize pr ID --project P [--proposal PID] [--path .github/workflows/NAME.yml] [--no-marker] [--json]

  The optimizer findings (docs/optimize.md): deterministic rules over the
  job data of the install (right-sizing, cache health, duration
  regression, queue time, spot preemptions, idle VMs, docker and
  compiler caches, disk pressure, egress), each with the effect, the
  steps to do, the evidence and the expected saving for 30 days. The list
  counts the findings with a saving under 0.05 USD and under 10 minutes
  in 30 days, and shows them only with --small. The controller
  runs the rules and keeps the findings. This command reads them and
  changes their status through the console API, so the install needs
  enable_console = true. On GCP, the CLI reads the console URL from the
  Cloud Run service and the console token from Secret Manager
  (secret NAME-console-token) with your Google credentials. Or set
  --console-url and JOBVM_CONSOLE_TOKEN. By default JobVM changes no
  workflow and no setting: "pr" opens a draft pull request only when the
  controller has optimizer_pull_requests = true. "fixed" and "pr" make a
  change marker, so the findings then use only the jobs after the change
  (jobvm markers -h). --no-marker makes none. --ignore-markers gives the
  findings of this call without some or all change markers; the controller
  does not store them.
`)

var mcpUsage = docsurl.Links(`usage: jobvm mcp --project P [--name jobvm] [--scope read|propose|operate] [--exclude owner/name,...] [--audit FILE] [--console-url URL] [--extensions]
       jobvm mcp --print-schema

  The data of the console as an MCP server on stdio (docs/optimize.md):
  the jobs, the optimizer findings and more. --print-schema prints the
  tools. Each tool call goes to the console API of the controller
  (enable_console = true), which runs the rules and reads the workflow
  files with its GitHub App. propose_change only validates a patch and
  stores it for a person to review; no tool writes to GitHub. A tool that
  changes the install needs --scope operate; it is never the default.
  Each tool call writes the audit event optimizer.tool_call as a JSON line
  to --audit (default: stderr).

  The server speaks MCP 2026-07-28 and the versions from 2024-11-05 to
  2025-11-25. A client that declares these MCP extensions gets them with no
  flag: Apps (charts and tables in the chat), Skills, Tasks (a long read
  becomes a task) and Events (a failed or waiting job, a spend limit, a
  failed check, a new saving; poll and push). A client that declares none
  gets the tools only.

  --extensions also gives the skills, and the tools doctor (read only),
  list_skills and get_skill, to a client that cannot negotiate.
  --extensions=false turns all extensions off.
`)

// mcpStdin is the input of jobvm mcp. Tests replace it.
var mcpStdin io.Reader = os.Stdin

// optimizeReport is the JSON output of jobvm optimize.
type optimizeReport struct {
	Install string   `json:"install"`
	Repos   []string `json:"repos,omitempty"`
	// Total is the number of findings that match. The API returns at
	// most optimizewire.MaxListFindings of them.
	Total     int  `json:"total"`
	Truncated bool `json:"truncated"`
	// Freshness is the age of the findings (the controller runs the
	// rules in the background). Nil: an older controller.
	Freshness *optimizewire.Freshness `json:"freshness,omitempty"`
	// MarkersIgnored: the result is one view without these change markers.
	MarkersIgnored int                   `json:"markers_ignored,omitempty"`
	Findings       []optimizewire.Record `json:"findings"`
}

var statusVerbs = map[string]string{"accept": optimizewire.StatusAccepted, "dismiss": optimizewire.StatusDismissed,
	"fixed": optimizewire.StatusFixed, "reopen": optimizewire.StatusNew}

// bindOld keeps the flags of the local rules run (before the console
// API). They have no effect now; a set flag prints a note.
func bindOld(fs *flag.FlagSet) (since *string, dry *bool) {
	since = fs.String("since", "", "no effect: the controller sets the rules window (14 days)")
	dry = fs.Bool("dry-run", false, "no effect: the CLI never runs the rules; the controller runs them")
	return since, dry
}

// optimizeCmd is "jobvm optimize".
func optimizeCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	verb, id := "list", ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, args = args[0], args[1:]
		if verb != "list" {
			if len(args) == 0 || strings.HasPrefix(args[0], "-") {
				fmt.Fprint(out, optimizeUsage)
				return 2, fmt.Errorf("optimize %s: want a finding ID", verb)
			}
			id, args = args[0], args[1:]
		}
	}
	if verb != "list" && verb != "show" && verb != "pr" && statusVerbs[verb] == "" {
		fmt.Fprint(out, optimizeUsage)
		return 2, fmt.Errorf("optimize: unknown command %q", verb)
	}
	if id != "" && (!optimizewire.ValidID(id) || (verb == "pr" && !strings.HasPrefix(id, "f-"))) {
		return 2, fmt.Errorf("optimize: %q is not a finding ID (f- and 12 hex characters)", id)
	}
	fs := flag.NewFlagSet("optimize", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { printHelp(out, fs, optimizeUsage) }
	var c common
	c.bind(fs)
	since, dry := bindOld(fs)
	status := fs.String("status", "", "only this status: "+strings.Join(optimizewire.Statuses, ", "))
	all := fs.Bool("all", false, "also the findings that the last run did not find (gone)")
	small := fs.Bool("small", false, "also list the findings with a small saving (under 0.05 USD and under 10 minutes in 30 days)")
	sortBy := fs.String("sort", "", "list: the first findings: usd (the largest saving of money first). Default: the saving of money and time together")
	asJSON := fs.Bool("json", false, "print JSON")
	reason := fs.String("reason", "", "the reason of a status change (stays in the findings store)")
	proposalID := fs.String("proposal", "", "the stored proposal ID (p-...) to open as a draft PR")
	wfPath := fs.String("path", "", "the workflow file path (.github/workflows/NAME.yml) when generating a runs-on PR")
	noMarker := fs.Bool("no-marker", false, "fixed and pr: make no change marker")
	ignore := fs.String("ignore-markers", "", "list and show: without these change markers, all or marker IDs with commas between them; nothing is stored")
	consoleURL := fs.String("console-url", "", "the controller URL (default: JOBVM_CONSOLE_URL, or the Cloud Run service URL)")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if *proposalID != "" && (!optimizewire.ValidID(*proposalID) || !strings.HasPrefix(*proposalID, "p-")) {
		return 2, fmt.Errorf("--proposal: %q is not a proposal ID (p- and 12 hex characters)", *proposalID)
	}
	if verb != "list" && len(c.repos) > 0 {
		return 2, fmt.Errorf("optimize %s: --repo is only for the list of the findings; remove it", verb)
	}
	if *ignore != "" && verb != "list" && verb != "show" {
		return 2, fmt.Errorf("optimize %s: --ignore-markers is only for the list and for show; remove it", verb)
	}
	if *ignore != "" && !consoleapi.ValidMarkerIDs(*ignore) {
		return 2, errors.New("--ignore-markers: want all, or marker IDs with commas between them (jobvm markers list)")
	}
	if *sortBy != "" && !slices.Contains(optimizewire.FindingSorts, *sortBy) {
		return 2, fmt.Errorf("--sort: want %s", strings.Join(optimizewire.FindingSorts, ", "))
	}
	if *sortBy != "" && verb != "list" {
		return 2, fmt.Errorf("optimize %s: --sort is only for the list of the findings; remove it", verb)
	}
	if *status != "" && !slices.Contains(optimizewire.Statuses, *status) {
		return 2, fmt.Errorf("--status: want one of %s", strings.Join(optimizewire.Statuses, ", "))
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	if *since != "" || *dry {
		fmt.Fprintln(stderr, docsurl.Links("Note: --since and --dry-run have no effect: the controller runs the rules (docs/optimize.md)."))
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	a, err := optimizeTarget(ctx, c, *consoleURL)
	if err != nil {
		return targetCode(err), err
	}
	switch verb {
	case "show":
		env, err := a.Call(ctx, "get_finding", withIgnore(map[string]any{"id": id}, *ignore))
		if err != nil {
			return 1, err
		}
		var d optimizewire.FindingDetail
		if _, err := envelopeData(env, &d); err != nil {
			return 1, err
		}
		c.advise(&d.Record)
		if *asJSON {
			return 0, writeIndented(out, d)
		}
		if s := consoleapi.IgnoredText(d.MarkersIgnored); s != "" {
			fmt.Fprintln(out, s)
		}
		printFinding(out, c, &d.Record, d.Proposals)
		printMarkerNote(out, c, d.Marker)
		if d.Comparison != nil {
			printComparison(out, d.Comparison)
		}
		return 0, nil
	case "pr":
		res, err := a.OpenPR(ctx, id, *proposalID, *wfPath, *noMarker)
		if err != nil {
			return 1, err
		}
		if *asJSON {
			if res.Result == "rejected" {
				_ = writeIndented(out, res)
				return 1, fmt.Errorf("optimize pr: proposal rejected (%s)", strings.Join(res.FailedChecks, ", "))
			}
			return 0, writeIndented(out, res)
		}
		switch res.Result {
		case "opened":
			if res.PullRequest == nil {
				return 1, errors.New("optimize pr: missing pull request in answer")
			}
			fmt.Fprintf(out, "%s: opened draft PR #%d (proposal %s, branch %s): %s\n",
				res.FindingID, res.PullRequest.Number, res.ProposalID, res.PullRequest.Branch, res.PullRequest.URL)
			printMarkerNote(out, c, res.Marker)
			return 0, nil
		case "already_open":
			if res.PullRequest == nil {
				return 1, errors.New("optimize pr: missing pull request in answer")
			}
			fmt.Fprintf(out, "%s: draft PR #%d is already open (branch %s): %s\n",
				res.FindingID, res.PullRequest.Number, res.PullRequest.Branch, res.PullRequest.URL)
			printMarkerNote(out, c, res.Marker)
			return 0, nil
		case "rejected":
			return 1, fmt.Errorf("optimize pr: proposal rejected (%s)", strings.Join(res.FailedChecks, ", "))
		}
		return 1, fmt.Errorf("optimize pr: unexpected result %q", res.Result)
	case "list":
	default:
		r, err := a.SetStatus(ctx, id, statusVerbs[verb], *reason, *noMarker)
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(out, "%s: status %s.\n", r.ID, r.Status)
		printMarkerNote(out, c, r.Marker)
		return 0, nil
	}
	list := func(repo string) (env json.RawMessage, l optimizewire.FindingList, cut bool, err error) {
		in := withIgnore(map[string]any{"status": *status, "include_inactive": *all, "limit": optimizewire.MaxListFindings}, *ignore)
		if *sortBy != "" {
			in["sort"] = *sortBy
		}
		if repo != "" {
			in["repo"] = repo
		}
		if env, err = a.Call(ctx, "list_findings", in); err == nil {
			cut, err = envelopeData(env, &l)
		}
		return env, l, cut, err
	}
	rep := optimizeReport{Install: c.name, Repos: c.repos}
	env, l, cut, err := list("")
	if err != nil {
		return 1, err
	}
	rep.Truncated, rep.Total, rep.Findings, rep.MarkersIgnored = cut, l.Total, l.Findings, l.MarkersIgnored
	if len(c.repos) > 0 {
		total := 0
		if cut {
			// The answer does not have all findings: ask for each repository.
			rep.Truncated, l.Findings = false, nil
			for _, r := range c.repos {
				_, one, cut, err := list(r)
				if err != nil {
					return 1, err
				}
				l.Findings, rep.Truncated = append(l.Findings, one.Findings...), rep.Truncated || cut
				total += one.Total
			}
		}
		rep.Findings = []optimizewire.Record{}
		for _, f := range l.Findings {
			if c.wantsRepo(f.Scope.Repo) && !slices.ContainsFunc(rep.Findings, func(x optimizewire.Record) bool { return x.ID == f.ID }) {
				rep.Findings = append(rep.Findings, f)
			}
		}
		rep.Total = len(rep.Findings)
		if rep.Truncated {
			rep.Total = total
		}
	}
	for i := range rep.Findings {
		c.advise(&rep.Findings[i])
	}
	var fr struct {
		Freshness *optimizewire.Freshness `json:"freshness"`
	}
	if json.Unmarshal(env, &fr) == nil {
		rep.Freshness = fr.Freshness
	}
	if *asJSON {
		return 0, writeIndented(out, rep)
	}
	printOptimize(out, c, rep, *small)
	return 0, nil
}

// withIgnore adds the ignored change markers to the arguments of a tool. An
// older controller does not know the name, so an empty list is not in them.
func withIgnore(in map[string]any, ignore string) map[string]any {
	if ignore != "" {
		in["ignore_markers"] = ignore
	}
	return in
}

// advise sets the advice of a finding and gives its commands the flags of
// the install.
func (c common) advise(r *optimizewire.Record) {
	r.Change.Text = c.cmd(r.Change.Text)
	r.Advise()
	r.Advice.Steps = slices.Clone(r.Advice.Steps)
	for i, s := range r.Advice.Steps {
		r.Advice.Steps[i] = c.cmd(s)
	}
}

// jobsCommand lists the jobs of a finding; "": the finding has no filter.
func (c common) jobsCommand(a *optimizewire.Advice) string {
	if len(a.Jobs) == 0 {
		return ""
	}
	s := "jobvm jobs"
	for _, k := range []string{"view", "days", "repo", "workflow", "q", "class", "error"} {
		if v := a.Jobs[k]; v != "" {
			s += " --" + k + " " + shellWord(textcut.Printable(v))
		}
	}
	return c.cmd(s)
}

// shellWord quotes a value for the shell when it needs it.
func shellWord(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:@,+", r))
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func writeIndented(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func changeText(ch optimizewire.Change) string {
	switch {
	case ch.From != "" && ch.To != "":
		return ch.From + " -> " + ch.To
	case ch.To != "":
		return ch.To
	case ch.Where != "":
		return ch.Kind + ": " + ch.Where
	}
	return ch.Kind
}

func printOptimize(out io.Writer, c common, rep optimizeReport, small bool) {
	fmt.Fprintf(out, "Optimizer findings of install %s%s (the controller runs the rules and keeps the findings)\n", rep.Install, ofRepos(rep.Repos))
	if s := consoleapi.IgnoredText(rep.MarkersIgnored); s != "" {
		fmt.Fprintln(out, s)
	}
	if f := rep.Freshness; f != nil {
		switch {
		case f.Refreshing && f.AsOf == nil:
			fmt.Fprintln(out, "Note: the controller runs the rules for the first time now. Run the command again in one or two minutes.")
		case f.Refreshing:
			fmt.Fprintf(out, "Note: the findings are of %s UTC. The controller runs the rules now; run the command again in one or two minutes.\n", f.AsOf.UTC().Format("2006-01-02 15:04"))
		case f.Stale && f.AsOf != nil:
			fmt.Fprintf(out, "Note: the findings are of %s UTC.\n", f.AsOf.UTC().Format("2006-01-02 15:04"))
		}
		if f.Error != "" {
			fmt.Fprintf(out, "Note: the last rules run failed: %s\n", f.Error)
		}
		if f.Note != "" {
			fmt.Fprintf(out, "Note: %s.\n", f.Note)
		}
	}
	if rep.Truncated {
		fmt.Fprintf(out, "Note: the API returns at most %d findings; %d match. To see others: --repo OWNER/REPO, or --sort usd.\n", optimizewire.MaxListFindings, rep.Total)
	}
	if len(rep.Findings) == 0 && len(rep.Repos) > 0 {
		fmt.Fprintf(out, "No findings of %s.\n", c.repoNames())
		return
	}
	if len(rep.Findings) == 0 {
		fmt.Fprintln(out, "No findings. The rules need the events job.timeline, job.usage and cache.op of the window.")
		return
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, 0)
	hidden := 0
	fmt.Fprintln(tw, "ID\tFINDING\tWHERE\tUSD/30D\tMIN/30D\tBASIS\tCONFIDENCE\tSTATUS\tCHANGE")
	var usd, min, co2 float64
	open, unknown, partly := 0, 0, false
	for _, r := range rep.Findings {
		st := r.Status
		if !r.Active {
			st += " (gone)"
		}
		r.Advise()
		if r.Advice.Small && !small {
			hidden++
		} else {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, textcut.Printable(r.Advice.Headline), textcut.Printable(r.Advice.Where), usd30(r.Saving), min30(r.Saving),
				basisCell(r.Saving), r.Confidence, st, textcut.Printable(changeText(r.Change)))
		}
		if r.Active && (r.Status == optimizewire.StatusNew || r.Status == optimizewire.StatusAccepted) {
			open++
			if r.Saving.NotMeasured() {
				unknown++
			}
			if !r.OwnLimit() {
				usd += r.Saving.USD30d
				min += r.Saving.Minutes30d
			}
			co2 += r.Saving.CO2eG30d
			partly = partly || r.Saving.AtLeast()
		}
	}
	if hidden < len(rep.Findings) {
		tw.Flush()
		fmt.Fprintln(out)
	}
	if hidden > 0 {
		fmt.Fprintf(out, "%s: under 0.05 USD and under 10 minutes in 30 days each. To list them: --small.\n", plural.N(hidden, "small finding", "small findings"))
	}
	// Two findings can save the same time, and an "at most" value can be in
	// the total: only one finding alone gives a total that is "at least".
	atLeast := partly && open == 1
	total := optimizewire.AmountText(usd, min, co2, atLeast) + " per 30 days"
	if !atLeast && !strings.HasPrefix(total, "under") {
		total = "about " + total
	}
	if open > 0 && unknown == open {
		total = "saving not measured"
	}
	if partly && !atLeast {
		total += ". Some savings are only partly measured"
	}
	what := plural.N(open, "open finding", "open findings")
	if rep.Truncated {
		what = fmt.Sprintf("%d open findings of the %d in this list (%d match)", open, len(rep.Findings), rep.Total)
	}
	fmt.Fprintf(out, "%s: %s. %s prints the steps and the evidence.\n", what, total, c.cmd("\"jobvm optimize show ID\""))
}

func printFinding(out io.Writer, c common, r *optimizewire.Record, ps []optimizewire.Proposal) {
	r.Advise()
	a := r.Advice
	fmt.Fprintf(out, "%s\n%s\n", textcut.Printable(a.Headline), textcut.Printable(a.Where))
	if a.Effect != "" {
		fmt.Fprintf(out, "\n%s\n", textcut.Printable(a.Effect))
	}
	if a.Error != "" {
		fmt.Fprintf(out, "The error: %s\n", textcut.Printable(a.Error))
	}
	fmt.Fprintln(out, "\nWhat to do:")
	if r.Change.To != "" {
		fmt.Fprintf(out, "  The change: %s\n", textcut.Printable(changeText(r.Change)))
	}
	for i, s := range a.Steps {
		fmt.Fprintf(out, "  %d. %s\n", i+1, textcut.Printable(s))
	}
	if s := c.jobsCommand(a); s != "" {
		fmt.Fprintf(out, "The jobs: %s\n", s)
	}
	if len(r.Examples) > 0 {
		fmt.Fprintf(out, "Example jobs: %s\n", textcut.Printable(strings.Join(r.Examples, " ")))
	}
	fmt.Fprintf(out, "\nFinding %s, rule %s, kind %s, confidence %s, status %s", r.ID, r.Rule, r.Kind, r.Confidence, r.Status)
	if !r.Active {
		fmt.Fprint(out, " (not in the last run)")
	}
	fmt.Fprintf(out, "\n%s\n", textcut.Printable(r.Detail))
	fmt.Fprintln(out, "\nEvidence:")
	for _, e := range r.Evidence {
		fmt.Fprintf(out, "  %s: %g %s (%s)\n", textcut.Printable(optimizewire.EvidenceWords(e.Name)), e.Value, e.Unit, textcut.Printable(e.Name))
	}
	if c := r.Commits; c != nil {
		fmt.Fprintf(out, "  commits: last fast %s, first slow %s (%s)\n", c.Base, c.Head, textcut.Printable(c.Branch))
	}
	if r.Saving.NotMeasured() {
		fmt.Fprintf(out, "\nSaving: not measured: %s.\n", textcut.Printable(r.Saving.Method))
	} else {
		fmt.Fprintf(out, "\nSaving: %s (%s): %s.\n", r.Saving.Text(), savingSource(r.Saving), textcut.Printable(r.Saving.Method))
	}
	if t := textcut.Printable(r.Change.Text); t != "" && t != textcut.Printable(strings.Join(a.Steps, " ")) {
		fmt.Fprintf(out, "\nText of the rule: %s\n", t)
	}
	if o := r.Outcome; o != nil {
		fmt.Fprintf(out, "\nOutcome: %s.\n", o.Text())
	}
	if len(r.History) > 0 {
		fmt.Fprintln(out, "\nHistory:")
		for _, h := range r.History {
			fmt.Fprintf(out, "  %s %s -> %s by %s %s\n", h.At.UTC().Format("2006-01-02 15:04"), h.From, h.To, textcut.Printable(h.By), textcut.Printable(h.Reason))
		}
	}
	for _, p := range ps {
		fmt.Fprintf(out, "\nProposal %s by %s (%s), %s, confidence %s, file checked %v:\n  %s\n", p.ID, textcut.Printable(p.Caller), p.Face,
			p.CreatedAt.UTC().Format("2006-01-02 15:04"), p.Confidence, p.FileChecked, textcut.Printable(p.Explanation))
		for _, e := range p.Patch.Edits {
			fmt.Fprintf(out, "  %s %s: %q -> %q\n", textcut.Printable(p.Patch.Path), textcut.Printable(e.YAMLPath), e.Old, e.New)
		}
		if pr := p.PullRequest; pr != nil {
			fmt.Fprintf(out, "  PR #%d (draft=%v, %s -> %s): %s\n", pr.Number, pr.Draft, textcut.Printable(pr.Branch), textcut.Printable(pr.Base), textcut.Printable(pr.URL))
		}
	}
}

// mcpGuard is the part of the guardrails of the tool API that jobvm mcp
// adds in front of the console API: the --scope and the --exclude of the
// session, the tool allow-list, and the audit event of each call. The
// controller applies all other guardrails (docs/optimize.md,
// "Guardrails").
type mcpGuard struct {
	API     *consoleAPI
	Scope   string
	Exclude []string
	Caller  string
	Emit    func(ctx context.Context, ev events.Event)
	// Ext holds the tools of --extensions (skills, doctor). Nil: none.
	// They are read only, so every scope may call them. They pass the
	// same allow-list, exclude and audit as the optimizer tools.
	Ext *mcpExt
}

func toolErr(code, format string, a ...any) *optimizewire.ToolError {
	return &optimizewire.ToolError{Code: code, Message: fmt.Sprintf(format, a...)}
}

// toolName keeps a tool name short and plain for the audit event.
func toolName(s string) string {
	if len(s) > 40 || strings.ContainsFunc(s, func(r rune) bool { return !(r == '_' || r >= 'a' && r <= 'z') }) {
		return "other"
	}
	return s
}

func (g *mcpGuard) excluded(repo string) bool { return optimizewire.RepoIn(g.Exclude, repo) }

// Call implements toolCall.
func (g *mcpGuard) Call(ctx context.Context, tool string, args json.RawMessage) (env json.RawMessage, err error) {
	sum := sha256.Sum256(args)
	defer func() {
		err = consoleapi.ExcludeErr(err, g.Exclude) // an error can name a repository
		reason := events.CallOK
		var te *optimizewire.ToolError
		switch {
		case errors.As(err, &te) && te.Code == "limit":
			reason = events.CallLimit
		case errors.As(err, &te) && te.Code == "denied":
			reason = events.Denied
		case err != nil:
			reason = events.Error
		}
		if g.Emit != nil {
			g.Emit(ctx, events.Event{Name: events.OptimizerToolCall, Reason: reason, Details: map[string]any{
				"tool": toolName(tool), "face": "mcp", "caller": g.Caller, "args_sha256": hex.EncodeToString(sum[:8]), "result_bytes": len(env)}})
		}
	}()
	// The names of the arguments are checked before anything reads them.
	if g.Ext != nil && g.Ext.has(tool) {
		if err := exactArgs(args, g.Ext.input(tool)); err != nil {
			return nil, toolErr("bad_args", "%v", err)
		}
		return g.Ext.call(ctx, tool, args)
	}
	if t, ok := consoleapi.FindTool(tool); ok {
		if err := exactArgs(args, consoleapi.InputSchema(t.Params())); err != nil {
			return nil, toolErr("invalid_argument", "%v", err)
		}
		return g.consoleTool(ctx, t, args)
	}
	tools := optimizewire.Tools()
	ti := slices.IndexFunc(tools, func(t optimizewire.ToolSpec) bool { return t.Name == tool })
	if ti < 0 {
		return nil, toolErr("unknown_tool", "no tool %q", toolName(tool))
	}
	if !tools[ti].ReadOnly && !consoleapi.Allows(g.Scope, optimizewire.ScopePropose) {
		return nil, toolErr("denied", "the scope %q cannot propose; it needs %q", g.Scope, optimizewire.ScopePropose)
	}
	if err := exactArgs(args, tools[ti].InputSchema); err != nil {
		return nil, toolErr("invalid_argument", "%v", err)
	}
	if len(strings.TrimSpace(string(args))) == 0 || strings.TrimSpace(string(args)) == "null" {
		args = json.RawMessage("{}")
	}
	var in struct {
		Repo  string `json:"repo"`
		Patch struct {
			Repo string `json:"repo"`
		} `json:"patch"`
	}
	_ = json.Unmarshal(args, &in) // the controller checks the arguments
	if g.excluded(in.Repo) || g.excluded(in.Patch.Repo) {
		return nil, toolErr("denied", "the repository is excluded")
	}
	if tool == "query_jobs" {
		var q map[string]json.RawMessage
		if json.Unmarshal(args, &q) == nil && q != nil && (q["limit"] == nil || string(q["limit"]) == "null") {
			q["limit"] = json.RawMessage(strconv.Itoa(factRows))
			args, _ = json.Marshal(q)
		}
	}
	env, err = g.API.post(ctx, tool, args)
	if err != nil || len(g.Exclude) == 0 {
		return env, err
	}
	return g.filter(tool, env)
}

// filter removes the findings and the jobs of the excluded repositories from
// an answer.
func (g *mcpGuard) filter(tool string, env json.RawMessage) (json.RawMessage, error) {
	var e map[string]json.RawMessage
	if err := json.Unmarshal(env, &e); err != nil {
		return nil, fmt.Errorf("optimizer API: bad answer: %w", err)
	}
	switch tool {
	case "get_finding":
		var d optimizewire.FindingDetail
		if err := json.Unmarshal(e["data"], &d); err != nil {
			return nil, fmt.Errorf("optimizer API: bad answer data: %w", err)
		}
		if g.excluded(d.Record.Scope.Repo) {
			return nil, toolErr("not_found", "no finding %q", d.Record.ID)
		}
	case "list_findings":
		var l optimizewire.FindingList
		if err := json.Unmarshal(e["data"], &l); err != nil {
			return nil, fmt.Errorf("optimizer API: bad answer data: %w", err)
		}
		keep := l.Findings[:0]
		for _, r := range l.Findings {
			if g.excluded(r.Scope.Repo) {
				l.Total--
				continue
			}
			keep = append(keep, r)
		}
		l.Findings = keep
		b, err := json.Marshal(l)
		if err != nil {
			return nil, err
		}
		e["data"] = b
	case "query_jobs":
		// Call refuses an excluded repository, so this is a second protection.
		b, _, err := consoleapi.Exclude(e["data"], g.Exclude)
		if err != nil {
			return nil, fmt.Errorf("optimizer API: bad answer data: %w", err)
		}
		e["data"] = b
	}
	// A finding or a file of another repository can name it, and also the
	// provenance.
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	if b, err = consoleapi.ExcludeNames(b, g.Exclude); err != nil {
		return nil, fmt.Errorf("optimizer API: bad answer data: %w", err)
	}
	return b, nil
}

// mcpCmd is "jobvm mcp".
func mcpCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr) // stdout is the protocol
	fs.Usage = func() { printHelp(os.Stderr, fs, mcpUsage) }
	var c common
	c.bind(fs)
	scope := fs.String("scope", optimizewire.ScopePropose, "read (the read tools), propose (also propose_change) or operate (also the tools that change the install; the controller must allow them too)")
	exclude := fs.String("exclude", "", "repositories that the tools never show or read (a comma list of owner/name)")
	audit := fs.String("audit", "", "a file for the audit events (JSON lines); default: stderr")
	since, _ := bindOld(fs)
	schema := fs.Bool("print-schema", false, "print the tool list and exit")
	extensions := fs.Bool("extensions", false, "give the tools doctor, list_skills and get_skill, and the skills, to each client; without this flag, a client gets the extensions that it can negotiate; false: no extensions")
	consoleURL := fs.String("console-url", "", "the controller URL (default: JOBVM_CONSOLE_URL, or the Cloud Run service URL)")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	extOff := false // --extensions=false
	fs.Visit(func(f *flag.Flag) { extOff = extOff || f.Name == "extensions" && !*extensions })
	if len(c.repos) > 0 && !*extensions {
		return 2, errors.New("jobvm mcp: --repo is only for the doctor of --extensions; to hide a repository, use --exclude")
	}
	if *schema {
		// The tools as a client of the newest version sees them.
		full := []map[string]any{}
		for _, t := range append(mcpToolList(consoleapi.ScopeOperate, true), (&mcpExt{}).tools()...) {
			full = append(full, t.wire(mcpRequest{Modern: true, Version: mcpModern}))
		}
		return 0, writeIndented(out, map[string]any{"api_version": optimizewire.APIVersion, "mcp_versions": append([]string{mcpModern}, mcpVersions...), "tools": full})
	}
	if !slices.Contains(consoleapi.Scopes, *scope) {
		return 2, fmt.Errorf("--scope: want read, propose or operate, got %q", *scope)
	}
	ex, err := consoleapi.ParseExclude(*exclude)
	if err != nil {
		return 2, fmt.Errorf("--exclude: %w", err)
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	if *since != "" {
		fmt.Fprintln(os.Stderr, docsurl.Links("Note: --since has no effect: the controller sets the rules window (docs/optimize.md)."))
	}
	var w io.Writer = os.Stderr
	if *audit != "" {
		f, err := os.OpenFile(*audit, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return 1, err
		}
		// /dev/stderr, /dev/null or a FIFO keeps its mode.
		if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
			if err := f.Chmod(0o600); err != nil {
				_ = f.Close()
				return 1, err
			}
		}
		defer func() {
			if cerr := f.Close(); cerr != nil {
				fmt.Fprintf(os.Stderr, "audit log close: %v\n", cerr)
			}
		}()
		w = f
	}
	em := &events.Emitter{Log: slog.New(slog.NewJSONHandler(w, nil)), Install: c.name}
	a, err := optimizeTarget(ctx, c, *consoleURL)
	if err != nil {
		return targetCode(err), err
	}
	caller := "cli"
	if u := firstEnv("USER", "LOGNAME"); u != "" {
		caller = "cli:" + u
	}
	g := &mcpGuard{API: a, Scope: *scope, Exclude: ex, Caller: caller, Emit: em.Emit}
	s := &mcpServer{Call: g.Call, Version: versionString(), Scope: *scope}
	if !extOff {
		if s.Ext, err = newMCPExt(c, ex, a, *extensions); err != nil {
			return 1, err
		}
		g.Ext = s.Ext
	}
	return 0, s.Serve(ctx, mcpStdin, out)
}

// usd30 and min30 are the cells of a table; "-": not measured, or no such
// part of the saving.
func usd30(s optimizewire.Saving) string {
	switch {
	case s.USD30d == 0 && (s.NotMeasured() || s.Minutes30d > 0 || s.CO2eG30d > 0):
		return "-"
	case s.USD30d > 0 && s.USD30d < 0.005:
		return "<0.01"
	}
	return fmt.Sprintf("%.2f", s.USD30d)
}

func min30(s optimizewire.Saving) string {
	switch {
	case s.Minutes30d == 0 && (s.NotMeasured() || s.USD30d > 0 || s.CO2eG30d > 0):
		return "-"
	case s.AtLeast() && s.Minutes30d < 10:
		return fmt.Sprintf("%.1f", s.Minutes30d)
	case s.Minutes30d > 0 && s.Minutes30d < 1:
		return "<1"
	}
	return fmt.Sprintf("%.0f", s.Minutes30d)
}

// basisCell is the basis in a table. It has the words of the other texts
// for a saving that is not or only partly known.
func basisCell(s optimizewire.Saving) string {
	switch {
	case s.AtLeast():
		return "partly measured"
	case s.Basis == "no_data":
		return "not measured"
	}
	return s.Basis
}

// savingSource is the basis of a saving with its days of data. A finding
// of an older version has no days.
func savingSource(s optimizewire.Saving) string {
	basis := s.Basis
	if s.AtLeast() {
		basis = "partly measured"
	}
	if d := span30.DaysText(s.DataDays, s.FewRuns); d != "" {
		return basis + ", " + d
	}
	return basis
}
