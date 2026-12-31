// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

// The plan of jobvm setup gitlab (phase 2 of
// the design notes). One JobVM tag needs
// one runner in each place where a job can ask for it: a group of
// Config.Groups, or a project of Config.Projects outside the groups. The
// plan has the tags that the operator names and the tags that a scan of
// the .gitlab-ci.yml files finds. The CLI prints the plan; the controller
// applies it (server/gitlab_setup.go), so the controller service account
// makes the token secrets. No function of this file reads a token.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/jobvm/cli/provider"
)

// DefaultScanProjects is the default limit of the projects of one scan.
const DefaultScanProjects = 50

// CIFile is the CI file that the scan reads.
const CIFile = ".gitlab-ci.yml"

// Target is one place of tag set runners: a group, or a project outside
// the groups.
type Target struct {
	Type RunnerType `json:"type"`
	Path string     `json:"path"`
}

// String returns "group PATH" or "project PATH".
func (t Target) String() string {
	if t.Type == GroupRunner {
		return "group " + t.Path
	}
	return "project " + t.Path
}

// Forge returns the forge target of t.
func (t Target) Forge() provider.ForgeTarget {
	if t.Type == GroupRunner {
		return provider.ForgeTarget{Owner: t.Path}
	}
	o, r := SplitPath(t.Path)
	return provider.ForgeTarget{Owner: o, Repo: r}
}

// groupOf returns the group of c that has the project path p, the
// longest match. Empty: no group.
func groupOf(c *Config, p string) string {
	best := ""
	for _, g := range c.Groups {
		if strings.HasPrefix(strings.ToLower(p), strings.ToLower(g)+"/") && len(g) > len(best) {
			best = g
		}
	}
	return best
}

// Setup makes the plan of the tag set runners.
type Setup struct {
	Client *Client
	Cfg    *Config
	// EnvMatch tells if a tag belongs to this install (its env= label).
	// Nil: each tag belongs to it.
	EnvMatch func(tag string) bool
	// HasToken tells if the token store has a token for a store key. The
	// CLI checks that the secret has an enabled version; it does not read
	// the value. Nil: not known.
	HasToken func(ctx context.Context, key string) (bool, error)
	// MaxProjects limits the projects of a scan. 0: DefaultScanProjects.
	MaxProjects int
}

// Targets returns the places of the runners: the groups, then the
// projects outside the groups. A numeric project ID becomes its path.
func (s *Setup) Targets(ctx context.Context) ([]Target, error) {
	var out []Target
	for _, g := range s.Cfg.Groups {
		out = append(out, Target{Type: GroupRunner, Path: g})
	}
	for _, p := range s.Cfg.Projects {
		if _, err := strconv.ParseInt(p, 10, 64); err == nil {
			pr, err := s.Client.Project(ctx, p)
			if err != nil {
				return nil, fmt.Errorf("gitlab: project %s: %w", p, err)
			}
			p = pr.PathWithNamespace
		}
		if groupOf(s.Cfg, p) != "" {
			continue // the group runner serves it
		}
		t := Target{Type: ProjectRunner, Path: p}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out, nil
}

// targetOf returns the target that serves the project path p.
func (s *Setup) targetOf(p string) Target { return s.Cfg.TargetOf(p) }

// ScanResult is the result of a scan of the CI files.
type ScanResult struct {
	// Projects are the paths of the projects that the scan read.
	Projects []string `json:"projects"`
	// Tags maps each JobVM tag to the projects that use it.
	Tags map[string][]string `json:"tags"`
	// Problems are the jobs that JobVM cannot take (more tags, a bad
	// label, a variable in a tag) and the parts that the scan does not read.
	Problems []string `json:"problems,omitempty"`
	// Skipped are the projects that the scan did not read, with the reason.
	Skipped []string `json:"skipped,omitempty"`
	// More is true when the project limit cut the list.
	More bool `json:"more"`
}

// Scan reads the .gitlab-ci.yml file (default branch) of the projects of
// Config.Projects and of the projects of Config.Groups, at most
// MaxProjects projects, and finds the JobVM tags. It does not read the
// files of include:.
func (s *Setup) Scan(ctx context.Context) (*ScanResult, error) {
	max := s.MaxProjects
	if max <= 0 {
		max = DefaultScanProjects
	}
	res := &ScanResult{Tags: map[string][]string{}}
	type proj struct{ path, branch string }
	var list []proj
	seen := map[string]bool{}
	add := func(p Project) {
		if k := strings.ToLower(p.PathWithNamespace); !seen[k] && p.PathWithNamespace != "" {
			seen[k] = true
			list = append(list, proj{p.PathWithNamespace, p.DefaultBranch})
		}
	}
	for _, p := range s.Cfg.Projects {
		if len(list) >= max {
			res.More = true
			break
		}
		pr, err := s.Client.Project(ctx, p)
		if err != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("project %s: %s", p, shortErr(err)))
			continue
		}
		add(*pr)
	}
	for _, g := range s.Cfg.Groups {
		if len(list) >= max {
			res.More = true
			break
		}
		ps, more, err := s.Client.GroupProjects(ctx, g, max-len(list))
		if err != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("group %s: %s", g, shortErr(err)))
			continue
		}
		for _, p := range ps {
			add(p)
		}
		res.More = res.More || more
	}
	for _, p := range list {
		if p.branch == "" {
			res.Skipped = append(res.Skipped, "project "+p.path+": no default branch (empty repository)")
			continue
		}
		b, err := s.Client.RawFile(ctx, p.path, CIFile, p.branch)
		if IsNotFound(err) {
			res.Projects = append(res.Projects, p.path) // read: no CI file
			continue
		}
		if err != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("project %s: %s", p.path, shortErr(err)))
			continue
		}
		res.Projects = append(res.Projects, p.path)
		tags, problems := s.scanFile(b)
		for _, pr := range problems {
			res.Problems = append(res.Problems, "project "+p.path+": "+pr)
		}
		for _, t := range tags {
			if !slices.Contains(res.Tags[t], p.path) {
				res.Tags[t] = append(res.Tags[t], p.path)
			}
		}
	}
	return res, nil
}

const (
	maxCIYAMLNodes   = 20_000
	maxCIYAMLDepth   = 32
	maxCIYAMLAliases = 10_000 // a large file has one for each job; the nodes of an alias count too
)

func checkCIYAMLNode(root *yaml.Node) bool {
	var (
		nodes   int
		aliases int
		walk    func(n *yaml.Node, depth int) bool
	)
	walk = func(n *yaml.Node, depth int) bool {
		if n == nil {
			return true
		}
		if depth > maxCIYAMLDepth {
			return false
		}
		nodes++
		if nodes > maxCIYAMLNodes {
			return false
		}
		if n.Kind == yaml.AliasNode {
			aliases++
			if aliases > maxCIYAMLAliases {
				return false
			}
			return walk(n.Alias, depth+1)
		}
		for _, ch := range n.Content {
			if !walk(ch, depth+1) {
				return false
			}
		}
		return true
	}
	return walk(root, 0)
}

// scanFile returns the JobVM tags of one CI file and the problems.
func (s *Setup) scanFile(b []byte) (tags, problems []string) {
	if len(b) > 1<<20 {
		return nil, []string{CIFile + " exceeds 1 MiB"}
	}
	var node yaml.Node
	if err := yaml.Unmarshal(b, &node); err != nil {
		return nil, []string{CIFile + " is not valid YAML"}
	}
	if node.Kind != 0 && !checkCIYAMLNode(&node) {
		return nil, []string{CIFile + " exceeds YAML nesting or alias limits"}
	}
	var doc map[string]any
	if node.Kind != 0 {
		if err := node.Decode(&doc); err != nil {
			return nil, []string{CIFile + " is not valid YAML"}
		}
	}
	if _, ok := doc["include"]; ok {
		problems = append(problems, "the files of include: are not read")
	}
	names := make([]string, 0, len(doc))
	for k := range doc {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, job := range names {
		m, ok := doc[job].(map[string]any)
		if !ok {
			continue
		}
		raw, ok := m["tags"].([]any)
		if !ok {
			continue
		}
		var list []string
		for _, v := range raw {
			if str, ok := v.(string); ok {
				list = append(list, str)
			}
		}
		jobLabels, why := MapTags(list)
		switch {
		case why == TagNone:
			continue
		case slices.ContainsFunc(list, func(t string) bool { return strings.Contains(t, "$") }):
			problems = append(problems, fmt.Sprintf("job %s: a tag with a variable; the scan cannot know the value", job))
		case why != "":
			problems = append(problems, fmt.Sprintf("job %s: %s %q; JobVM takes no job with these tags: %s", job, why, list, TagError(list, why)))
		case s.EnvMatch != nil && !s.EnvMatch(jobLabels[0]):
			// The tag of another install: not a problem.
		default:
			if !slices.Contains(tags, jobLabels[0]) {
				tags = append(tags, jobLabels[0])
			}
		}
	}
	return tags, problems
}

func shortErr(err error) string {
	var e *APIError
	if errors.As(err, &e) {
		return fmt.Sprintf("%d %s", e.Status, e.Message)
	}
	return err.Error()
}

// The actions of a plan item.
const (
	// PlanCreate: no runner in GitLab; the controller makes it.
	PlanCreate = "create"
	// PlanReset: the runner exists, but no token is in the store; the
	// controller resets its token.
	PlanReset = "reset"
	// PlanOK: the runner exists and its token is in the store.
	PlanOK = "ok"
	// PlanCheck: the runner exists; the store state is not known (no
	// HasToken, or HasToken failed). The controller checks it, but the
	// CLI cannot see the result: it does not wait for a check item
	// (Waits).
	PlanCheck = "check"
)

// PlanItem is one runner of the plan.
type PlanItem struct {
	Tag    string `json:"tag"`
	Runner string `json:"runner"`
	Target Target `json:"target"`
	Action string `json:"action"`
	// Secret is the ID of the token secret. Empty: the tokens are in
	// memory (no token_secret_prefix).
	Secret string `json:"secret,omitempty"`
	// Projects are the projects whose CI file has the tag. Empty: a tag
	// that the operator named.
	Projects []string `json:"projects,omitempty"`
	// Note tells why the action is check (the error of HasToken), or
	// that a create replaces a runner of the earlier name.
	Note string `json:"note,omitempty"`
}

// Pending tells if the item goes to the controller (all but ok).
func (p PlanItem) Pending() bool { return p.Action != PlanOK }

// Waits tells if the CLI can wait for the item after the controller
// applies it: create and reset. A check item stays check when the CLI
// cannot read the secret state, so a wait for it never ends.
func (p PlanItem) Waits() bool { return p.Action == PlanCreate || p.Action == PlanReset }

// Plan returns the runners for the tags: each tag of named on each
// target, and each tag of the scan on the target of each project that
// uses it. A named tag must be one JobVM tag of this install.
func (s *Setup) Plan(ctx context.Context, named []string, scan *ScanResult) ([]PlanItem, error) {
	targets, err := s.Targets(ctx)
	if err != nil {
		return nil, err
	}
	type pair struct {
		tag string
		t   Target
	}
	var order []pair
	projects := map[pair][]string{}
	add := func(p pair, project string) {
		if _, ok := projects[p]; !ok {
			order = append(order, p)
			projects[p] = nil
		}
		if project != "" && !slices.Contains(projects[p], project) {
			projects[p] = append(projects[p], project)
		}
	}
	for _, tag := range named {
		jl, why := MapTags([]string{tag})
		if why != "" {
			return nil, fmt.Errorf("gitlab: the tag %q is not one JobVM tag (%s)", tag, why)
		}
		if s.EnvMatch != nil && !s.EnvMatch(jl[0]) {
			return nil, fmt.Errorf("gitlab: the tag %q has the env= of another install", tag)
		}
		for _, t := range targets {
			add(pair{jl[0], t}, "")
		}
	}
	if scan != nil {
		tags := make([]string, 0, len(scan.Tags))
		for t := range scan.Tags {
			tags = append(tags, t)
		}
		slices.Sort(tags)
		for _, tag := range tags {
			for _, p := range scan.Tags[tag] {
				add(pair{tag, s.targetOf(p)}, p)
			}
		}
	}
	runners := map[Target][]RunnerInfo{}
	var out []PlanItem
	for _, p := range order {
		name := s.Cfg.TagRunnerName(p.tag)
		key := StoreKey(name, p.t.Type, p.t.Path)
		item := PlanItem{Tag: p.tag, Runner: name, Target: p.t, Projects: projects[p]}
		if s.Cfg.TokenSecretPrefix != "" {
			item.Secret = TokenSecretID(s.Cfg.TokenSecretPrefix, key)
		}
		list, ok := runners[p.t]
		if !ok {
			if list, err = s.Client.Runners(ctx, p.t.Type, p.t.Path); err != nil {
				return nil, fmt.Errorf("gitlab: list the runners of %s: %w", p.t, err)
			}
			runners[p.t] = list
		}
		exists := slices.ContainsFunc(list, func(r RunnerInfo) bool { return r.Description == name })
		switch {
		case !exists:
			item.Action = PlanCreate
			if e := s.Cfg.EarlierRunnerName(p.tag); e != "" && slices.ContainsFunc(list, func(r RunnerInfo) bool { return r.Description == e }) {
				// The runner name of an earlier release (no install ID):
				// it keeps its jobs until the current runner is there. The
				// janitor then deletes it (prune.go, PruneRenamed).
				item.Note = "replaces the runner " + e + " (an earlier name); the runner janitor deletes it later"
			}
		case s.HasToken == nil:
			item.Action = PlanCheck
		default:
			has, err := s.HasToken(ctx, key)
			switch {
			case err != nil:
				item.Action = PlanCheck
				item.Note = "cannot read the token secret state: " + shortErr(err)
			case has:
				item.Action = PlanOK
			default:
				item.Action = PlanReset
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// SetupRequest is the body of the controller task POST
// /tasks/gitlab-setup: the runners to make or to check.
type SetupRequest struct {
	Items []SetupItem `json:"items"`
	// Rotate gives each runner of the items a new token (jobvm setup
	// gitlab --rotate; Forge.RotateToken). A missing runner is made.
	Rotate bool `json:"rotate,omitempty"`
}

// SetupItem is one runner of a SetupRequest.
type SetupItem struct {
	Tag    string `json:"tag"`
	Target Target `json:"target"`
}

// MaxSetupItems limits the items of one SetupRequest (the gitlab.com
// runner limit is 50 for each group or project on the Free tier).
const MaxSetupItems = 200

// RunnerTags returns the JobVM tags of the runners of this install in
// the places of the setting: the tag of each runner whose name is a
// runner name of its tag (Config.OwnRunnerName, the current or the
// earlier name). It reads at most max runner details; more is true when
// the limit cut the list. The doctor uses it (gcp.gitlab-image). No call
// reads a token.
func (s *Setup) RunnerTags(ctx context.Context, max int) (tags []string, more bool, err error) {
	targets, err := s.Targets(ctx)
	if err != nil {
		return nil, false, err
	}
	prefix := "jobvm-" + s.Cfg.Install + "-"
	reads := 0
	for _, t := range targets {
		list, err := s.Client.Runners(ctx, t.Type, t.Path)
		if err != nil {
			return tags, more, fmt.Errorf("gitlab: runners of %s: %w", t, err)
		}
		for _, r := range list {
			if !strings.HasPrefix(r.Description, prefix) {
				continue
			}
			if reads >= max {
				return tags, true, nil
			}
			reads++
			d, err := s.Client.Runner(ctx, r.ID)
			if err != nil {
				return tags, more, fmt.Errorf("gitlab: runner %d: %w", r.ID, err)
			}
			jl, why := MapTags(d.TagList)
			if why != "" {
				continue
			}
			if _, ok := s.Cfg.OwnRunnerName(d.Description, jl[0]); ok && !slices.Contains(tags, jl[0]) {
				tags = append(tags, jl[0])
			}
		}
	}
	return tags, false, nil
}
