// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// jobvm setup gitlab (preview, docs/gitlab.md): the plan of the GitLab
// tag set runners, and with --yes its apply by the controller. The CLI
// reads the GitLab API with the API token of the controller (in memory
// only) and the metadata of the token secrets. It never gets a runner
// token: the controller makes the runners and stores the tokens
// (POST /tasks/gitlab-setup, server/gitlab_setup.go).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/provider"
)

func setupCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 || args[0] != "gitlab" {
		const usage = "usage: jobvm setup gitlab [--tag T] [--max-projects N] [--no-scan] [--rotate] [--yes] [--json]"
		if len(args) == 1 && slices.Contains([]string{"-h", "-help", "--help"}, args[0]) {
			fmt.Fprintln(out, usage)
			return 0, nil
		}
		return 2, errors.New(usage)
	}
	fs := flag.NewFlagSet("setup gitlab", flag.ContinueOnError)
	var c common
	c.bindInstall(fs)
	var tags tagList
	fs.Var(&tags, "tag", "a JobVM tag for a runner in each group and project of the setting, for example jobvm/cpu=4 (repeat or comma-separate)")
	maxProjects := fs.Int("max-projects", gitlab.DefaultScanProjects, "scan at most this many projects")
	noScan := fs.Bool("no-scan", false, "do not scan the .gitlab-ci.yml files; use --tag only")
	yes := fs.Bool("yes", false, "apply the plan: the controller makes the runners and stores their tokens")
	rotate := fs.Bool("rotate", false, "give each runner of the plan a new token (with --yes); a VM that waits for a job with the old token gets no job")
	wait := fs.Duration("wait", 2*time.Minute, "with --yes: how long to wait for the controller")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return 2, err
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	d, err := provider.NewDoctor(c.provider)
	if err != nil {
		return 2, err
	}
	inst, _, err := d.Discover(ctx, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
	if err != nil {
		return 2, err
	}
	if inst.GitLab == nil {
		return 2, errors.New("GitLab is off for this install (Terraform gitlab = null)")
	}
	o := setupOptions{Tags: tags, MaxProjects: *maxProjects, Scan: !*noScan, Yes: *yes, Rotate: *rotate, Wait: *wait, Poll: 5 * time.Second, JSON: *asJSON, Doctor: c.cmd("jobvm doctor")}
	return setupGitLab(ctx, inst.GitLab, o, out)
}

// tagList is a repeatable, comma-separated flag of tags.
type tagList []string

func (t *tagList) String() string { return strings.Join(*t, ",") }

func (t *tagList) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*t = append(*t, p)
		}
	}
	return nil
}

type setupOptions struct {
	Tags        []string
	MaxProjects int
	Scan        bool
	Yes         bool
	Rotate      bool // all items of the plan get a new token
	Wait, Poll  time.Duration
	Doctor      string // the doctor command of the install
	JSON        bool
	HTTP        *http.Client // tests; nil: the default client
}

// setupReport is the JSON output of jobvm setup gitlab.
type setupReport struct {
	URL     string             `json:"url"`
	Scan    *gitlab.ScanResult `json:"scan,omitempty"`
	Plan    []gitlab.PlanItem  `json:"plan"`
	Applied bool               `json:"applied"`
	Done    bool               `json:"done"`
}

func setupGitLab(ctx context.Context, gl *provider.GitLabInstall, o setupOptions, out io.Writer) (int, error) {
	if gl.Token == nil {
		return 2, errors.New("no access to the GitLab API token secret of the controller (gitlab.token_secret_id)")
	}
	tok, err := gl.Token(ctx)
	if err != nil {
		return 2, fmt.Errorf("read the GitLab API token secret: %w", err)
	}
	cfg := &gitlab.Config{URL: gl.URL, Projects: gl.Projects, Groups: gl.Groups, Install: gl.Install, InstallID: gl.InstallID, TokenSecretPrefix: gl.TokenSecretPrefix}
	if cfg.Install == "" {
		cfg.Install = gitlab.DefaultInstall
	}
	env := gl.Env
	if env == "" {
		env = "production"
	}
	s := &gitlab.Setup{
		Client: &gitlab.Client{BaseURL: gl.URL, Token: gitlab.Token(strings.TrimSpace(tok)), HTTP: o.HTTP},
		Cfg:    cfg, MaxProjects: o.MaxProjects,
		EnvMatch: func(tag string) bool {
			p, err := labels.Parse([]string{tag})
			return err == nil && (p.Env == env || (p.Env == "" && env == "production"))
		},
	}
	if gl.TokenSecretPrefix != "" && gl.TokenSecretHasValue != nil {
		s.HasToken = func(ctx context.Context, key string) (bool, error) {
			return gl.TokenSecretHasValue(ctx, gitlab.TokenSecretID(gl.TokenSecretPrefix, key))
		}
	}
	rep := setupReport{URL: s.Client.Web()}
	if o.Scan {
		if rep.Scan, err = s.Scan(ctx); err != nil {
			return 2, err
		}
	}
	if len(o.Tags) == 0 && (rep.Scan == nil || len(rep.Scan.Tags) == 0) {
		if !o.JSON {
			printScan(out, rep.Scan)
		}
		return 2, errors.New("no JobVM tag: the scan found none; name the tags with --tag")
	}
	if rep.Plan, err = s.Plan(ctx, o.Tags, rep.Scan); err != nil {
		return 2, err
	}
	pending := pendingItems(rep.Plan)
	if o.Rotate {
		pending = allItems(rep.Plan)
	}
	if !o.JSON {
		printScan(out, rep.Scan)
		printPlan(out, rep.Plan)
	}
	if len(pending) == 0 {
		rep.Done = true
		return 0, finishSetup(out, o, rep, "Nothing to do: each runner exists and has its token secret.")
	}
	if !o.Yes {
		if o.Rotate {
			return 0, finishSetup(out, o, rep, fmt.Sprintf("Run again with --yes to give %d runners a new token. A VM that waits for a job with the old token gets no job; the repair poll launches its job again.", len(pending)))
		}
		return 0, finishSetup(out, o, rep, "Run again with --yes to apply. The controller makes the runners and stores each token in Secret Manager.")
	}
	if gl.Setup == nil {
		return 2, errors.New("cannot reach the controller task queue (JOBVM_TASKS_QUEUE); the setup needs the queue")
	}
	body, err := json.Marshal(gitlab.SetupRequest{Items: pending, Rotate: o.Rotate})
	if err != nil {
		return 2, err
	}
	if err := gl.Setup(ctx, body); err != nil {
		return 2, fmt.Errorf("put the setup task into the queue: %w", err)
	}
	rep.Applied = true
	if !o.JSON {
		fmt.Fprintf(out, "\nThe controller got the setup of %d runners. Wait for the result (at most %s).\n", len(pending), o.Wait)
		if o.Rotate {
			fmt.Fprintln(out, "The CLI cannot see a new token. The controller writes the event gitlab.runner rotated for each runner.")
		}
	}
	end := time.Now().Add(o.Wait)
	for {
		t := time.NewTimer(o.Poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return 2, ctx.Err()
		case <-t.C:
		}
		plan, err := s.Plan(ctx, o.Tags, rep.Scan)
		if err == nil && !slices.ContainsFunc(plan, gitlab.PlanItem.Waits) {
			rep.Plan = plan
			if !o.JSON {
				printPlan(out, plan)
			}
			// A check item stays check when the CLI cannot read the
			// secret state: no wait for it (it never ends).
			if n := countAction(plan, gitlab.PlanCheck); n > 0 {
				_ = finishSetup(out, o, rep, "")
				return 1, fmt.Errorf("the controller got the setup, but the CLI cannot confirm %d runners (action check, see the note of each item); read the controller log lines \"gitlab setup:\" or run %s", n, cmp.Or(o.Doctor, "jobvm doctor"))
			}
			rep.Done = true
			return 0, finishSetup(out, o, rep, "Done: each runner exists and has its token secret.")
		}
		if err == nil {
			rep.Plan = plan
		}
		if time.Now().After(end) {
			if !o.JSON {
				printPlan(out, rep.Plan)
			}
			_ = finishSetup(out, o, rep, "")
			return 1, errors.New("the setup is not complete in time; read the controller log lines \"gitlab setup:\" and run the setup again")
		}
	}
}

// countAction returns the number of plan items with this action.
func countAction(plan []gitlab.PlanItem, action string) int {
	n := 0
	for _, p := range plan {
		if p.Action == action {
			n++
		}
	}
	return n
}

// allItems returns all plan items as setup items (--rotate).
func allItems(plan []gitlab.PlanItem) []gitlab.SetupItem {
	out := make([]gitlab.SetupItem, 0, len(plan))
	for _, p := range plan {
		out = append(out, gitlab.SetupItem{Tag: p.Tag, Target: p.Target})
	}
	return out
}

// pendingItems returns the plan items that need a change, as setup items.
func pendingItems(plan []gitlab.PlanItem) []gitlab.SetupItem {
	var out []gitlab.SetupItem
	for _, p := range plan {
		if p.Pending() {
			out = append(out, gitlab.SetupItem{Tag: p.Tag, Target: p.Target})
		}
	}
	return out
}

func finishSetup(out io.Writer, o setupOptions, rep setupReport, text string) error {
	if o.JSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	if text != "" {
		fmt.Fprintln(out, "\n"+text)
	}
	return nil
}

func printScan(out io.Writer, r *gitlab.ScanResult) {
	if r == nil {
		return
	}
	more := ""
	if r.More {
		more = " (the limit cut the list: --max-projects)"
	}
	fmt.Fprintf(out, "Scan: %d projects read, %d JobVM tags found%s.\n", len(r.Projects), len(r.Tags), more)
	for _, p := range r.Problems {
		fmt.Fprintln(out, "  problem: "+p)
	}
	for _, s := range r.Skipped {
		fmt.Fprintln(out, "  not read: "+s)
	}
}

func printPlan(out io.Writer, plan []gitlab.PlanItem) {
	fmt.Fprintln(out)
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ACTION\tTAG\tTARGET\tRUNNER\tFROM")
	n := map[string]int{}
	for _, p := range plan {
		from := "--tag"
		if len(p.Projects) > 0 {
			from = strings.Join(p.Projects, ",")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", p.Action, p.Tag, p.Target, p.Runner, from)
		n[p.Action]++
	}
	w.Flush()
	for _, p := range plan {
		if p.Note != "" {
			fmt.Fprintf(out, "  %s %s: %s\n", p.Runner, p.Target, p.Note)
		}
	}
	fmt.Fprintf(out, "Plan: %d to create, %d to reset, %d to check, %d ok.\n", n[gitlab.PlanCreate], n[gitlab.PlanReset], n[gitlab.PlanCheck], n[gitlab.PlanOK])
}
