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
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/plural"
	"github.com/jobvm/cli/internal/span30"
	"github.com/jobvm/cli/internal/textcut"
)

var optimizeUsage = docsurl.Links(`usage: jobvm optimize [list] --project P [--name jobvm] [--repo owner/name] [--status S] [--all] [--json] [--console-url URL]
       jobvm optimize show ID --project P [--json]
       jobvm optimize accept|dismiss|fixed|reopen ID --project P [--reason TEXT]
       jobvm optimize pr ID --project P [--proposal PID] [--path .github/workflows/NAME.yml] [--json]

  The optimizer findings (docs/optimize.md): deterministic rules over the
  job data of the install (right-sizing, cache health, duration
  regression, queue time, spot preemptions, idle VMs, docker and
  compiler caches, disk pressure, egress), each with the evidence, the
  expected saving for 30 days and a suggested change. The controller
  runs the rules and keeps the findings. This command reads them and
  changes their status through the console API, so the install needs
  enable_console = true. On GCP, the CLI reads the console URL from the
  Cloud Run service and the console token from Secret Manager
  (secret NAME-console-token) with your Google credentials. Or set
  --console-url and JOBVM_CONSOLE_TOKEN. By default JobVM changes no
  workflow and no setting: "pr" opens a draft pull request only when the
  controller has optimizer_pull_requests = true.
`)

var mcpUsage = docsurl.Links(`usage: jobvm mcp --project P [--name jobvm] [--scope read|propose] [--exclude owner/name,...] [--audit FILE] [--console-url URL] [--extensions]
       jobvm mcp --print-schema

  The optimizer tool API as an MCP server on stdio (docs/optimize.md):
  list_findings, get_finding, query_jobs, get_workflow_file and
  propose_change. Each tool call goes to the console API of the
  controller (enable_console = true), which runs the rules and reads the
  workflow files with its GitHub App. propose_change only validates a
  patch and stores it for a person to review; no tool writes to GitHub.
  Each tool call writes the audit event optimizer.tool_call as a JSON line
  to --audit (default: stderr).

  --extensions (preview, off by default) adds the install skill (MCP
  Skills extension: skills/list, skills/get, resources, and the tools
  list_skills and get_skill) and the read-only tool doctor. A client that
  declares the MCP Tasks extension gets a task for doctor. Without the
  flag, the server is as before.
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
	Findings  []optimizewire.Record   `json:"findings"`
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
	fs.Usage = func() { fmt.Fprint(out, optimizeUsage); fs.PrintDefaults() }
	var c common
	c.bind(fs)
	since, dry := bindOld(fs)
	status := fs.String("status", "", "only this status: "+strings.Join(optimizewire.Statuses, ", "))
	all := fs.Bool("all", false, "also the findings that the last run did not find (gone)")
	asJSON := fs.Bool("json", false, "print JSON")
	reason := fs.String("reason", "", "the reason of a status change (stays in the findings store)")
	proposalID := fs.String("proposal", "", "the stored proposal ID (p-...) to open as a draft PR")
	wfPath := fs.String("path", "", "the workflow file path (.github/workflows/NAME.yml) when generating a runs-on PR")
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
		return 1, err
	}
	switch verb {
	case "show":
		env, err := a.Call(ctx, "get_finding", map[string]string{"id": id})
		if err != nil {
			return 1, err
		}
		var d optimizewire.FindingDetail
		if _, err := envelopeData(env, &d); err != nil {
			return 1, err
		}
		d.Record.Change.Text = c.cmd(d.Record.Change.Text)
		if *asJSON {
			return 0, writeIndented(out, d)
		}
		printFinding(out, &d.Record, d.Proposals)
		return 0, nil
	case "pr":
		res, err := a.OpenPR(ctx, id, *proposalID, *wfPath)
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
			return 0, nil
		case "already_open":
			if res.PullRequest == nil {
				return 1, errors.New("optimize pr: missing pull request in answer")
			}
			fmt.Fprintf(out, "%s: draft PR #%d is already open (branch %s): %s\n",
				res.FindingID, res.PullRequest.Number, res.PullRequest.Branch, res.PullRequest.URL)
			return 0, nil
		case "rejected":
			return 1, fmt.Errorf("optimize pr: proposal rejected (%s)", strings.Join(res.FailedChecks, ", "))
		}
		return 1, fmt.Errorf("optimize pr: unexpected result %q", res.Result)
	case "list":
	default:
		r, err := a.SetStatus(ctx, id, statusVerbs[verb], *reason)
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(out, "%s: status %s.\n", r.ID, r.Status)
		return 0, nil
	}
	list := func(repo string) (env json.RawMessage, l optimizewire.FindingList, cut bool, err error) {
		in := map[string]any{"status": *status, "include_inactive": *all, "limit": optimizewire.MaxListFindings}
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
	rep.Truncated, rep.Total, rep.Findings = cut, l.Total, l.Findings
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
		rep.Findings[i].Change.Text = c.cmd(rep.Findings[i].Change.Text)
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
	printOptimize(out, c, rep)
	return 0, nil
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

func printOptimize(out io.Writer, c common, rep optimizeReport) {
	fmt.Fprintf(out, "Optimizer findings of install %s%s (the controller runs the rules and keeps the findings)\n", rep.Install, ofRepos(rep.Repos))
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
	}
	if rep.Truncated {
		fmt.Fprintf(out, "Note: the API returns at most %d findings; %d match. Use --status.\n", optimizewire.MaxListFindings, rep.Total)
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
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tRULE/KIND\tSCOPE\tUSD/30D\tMIN/30D\tBASIS\tCONFIDENCE\tSTATUS\tCHANGE")
	var usd, min, co2 float64
	open, unknown, partly := 0, 0, false
	for _, r := range rep.Findings {
		st := r.Status
		if !r.Active {
			st += " (gone)"
		}
		fmt.Fprintf(tw, "%s\t%s/%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Rule, r.Kind, textcut.Printable(r.Scope.String()), usd30(r.Saving), min30(r.Saving),
			basisCell(r.Saving), r.Confidence, st, textcut.Printable(changeText(r.Change)))
		if r.Active && (r.Status == optimizewire.StatusNew || r.Status == optimizewire.StatusAccepted) {
			open++
			if r.Saving.NotMeasured() {
				unknown++
			}
			usd += r.Saving.USD30d
			min += r.Saving.Minutes30d
			co2 += r.Saving.CO2eG30d
			partly = partly || r.Saving.AtLeast()
		}
	}
	tw.Flush()
	fmt.Fprintln(out)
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
	fmt.Fprintf(out, "%s: %s. %s prints the evidence and the change.\n", plural.N(open, "open finding", "open findings"), total, c.cmd("\"jobvm optimize show ID\""))
}

func printFinding(out io.Writer, r *optimizewire.Record, ps []optimizewire.Proposal) {
	fmt.Fprintf(out, "%s: %s\n", r.ID, textcut.Printable(r.Title))
	fmt.Fprintf(out, "Rule %s, kind %s, scope %s, confidence %s, status %s", r.Rule, r.Kind, textcut.Printable(r.Scope.String()), r.Confidence, r.Status)
	if !r.Active {
		fmt.Fprint(out, " (not in the last run)")
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, textcut.Printable(r.Detail))
	fmt.Fprintln(out, "\nEvidence:")
	for _, e := range r.Evidence {
		fmt.Fprintf(out, "  %s: %g %s\n", textcut.Printable(e.Name), e.Value, e.Unit)
	}
	if c := r.Commits; c != nil {
		fmt.Fprintf(out, "  commits: last fast %s, first slow %s (%s)\n", c.Base, c.Head, textcut.Printable(c.Branch))
	}
	if r.Saving.NotMeasured() {
		fmt.Fprintf(out, "\nSaving: not measured: %s.\n", textcut.Printable(r.Saving.Method))
	} else {
		fmt.Fprintf(out, "\nSaving: %s (%s): %s.\n", r.Saving.Text(), savingSource(r.Saving), textcut.Printable(r.Saving.Method))
	}
	fmt.Fprintf(out, "\nSuggested change (%s): %s\n%s\n", r.Change.Kind, textcut.Printable(changeText(r.Change)), textcut.Printable(r.Change.Text))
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
	if g.Ext != nil && g.Ext.has(tool) {
		return g.Ext.call(ctx, tool, args)
	}
	tools := optimizewire.Tools()
	ti := slices.IndexFunc(tools, func(t optimizewire.ToolSpec) bool { return t.Name == tool })
	if ti < 0 {
		return nil, toolErr("unknown_tool", "no tool %q", toolName(tool))
	}
	if !tools[ti].ReadOnly && g.Scope != optimizewire.ScopePropose {
		return nil, toolErr("denied", "the scope %q cannot propose; it needs %q", g.Scope, optimizewire.ScopePropose)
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
	env, err = g.API.post(ctx, tool, args)
	if err != nil || len(g.Exclude) == 0 {
		return env, err
	}
	return g.filter(tool, env)
}

// filter removes the findings of the excluded repositories from an
// answer.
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
		return json.Marshal(e)
	}
	return env, nil
}

// mcpCmd is "jobvm mcp".
func mcpCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr) // stdout is the protocol
	fs.Usage = func() { fmt.Fprint(os.Stderr, mcpUsage); fs.PrintDefaults() }
	var c common
	c.bind(fs)
	scope := fs.String("scope", optimizewire.ScopePropose, "read (the read tools) or propose (also propose_change)")
	exclude := fs.String("exclude", "", "repositories that the tools never show or read (a comma list of owner/name)")
	audit := fs.String("audit", "", "a file for the audit events (JSON lines); default: stderr")
	since, _ := bindOld(fs)
	schema := fs.Bool("print-schema", false, "print the tool list and exit")
	extensions := fs.Bool("extensions", false, "also serve the skills and the doctor (MCP Skills and Tasks extensions, preview)")
	consoleURL := fs.String("console-url", "", "the controller URL (default: JOBVM_CONSOLE_URL, or the Cloud Run service URL)")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if len(c.repos) > 0 && !*extensions {
		return 2, errors.New("jobvm mcp: --repo is only for the doctor of --extensions; to hide a repository, use --exclude")
	}
	if *schema {
		return 0, writeIndented(out, map[string]any{"api_version": optimizewire.APIVersion, "mcp_versions": mcpVersions, "tools": optimizewire.Tools()})
	}
	if *scope != optimizewire.ScopeRead && *scope != optimizewire.ScopePropose {
		return 2, fmt.Errorf("--scope: want read or propose, got %q", *scope)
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
		defer f.Close()
		w = f
	}
	em := &events.Emitter{Log: slog.New(slog.NewJSONHandler(w, nil)), Install: c.name}
	var ex []string
	for _, r := range strings.Split(*exclude, ",") {
		if r = strings.TrimSpace(r); r != "" {
			ex = append(ex, r)
		}
	}
	a, err := optimizeTarget(ctx, c, *consoleURL)
	if err != nil {
		return 1, err
	}
	caller := "cli"
	if u := firstEnv("USER", "LOGNAME"); u != "" {
		caller = "cli:" + u
	}
	g := &mcpGuard{API: a, Scope: *scope, Exclude: ex, Caller: caller, Emit: em.Emit}
	s := &mcpServer{Call: g.Call, Version: versionString()}
	if *extensions {
		sk, err := loadSkills(skillsFS)
		if err != nil {
			return 1, err
		}
		g.Ext = &mcpExt{Skills: sk, Doctor: doctorViaCLI(c, ex)}
		s.Ext = g.Ext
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
