// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

// The runner janitor (phase 5 of docs/design/gitlab-runners-2026-11.md,
// docs/gitlab.md "The runner janitor"). It finds:
//
//   - the runners of this install that no place of the setting needs any
//     more: a runner whose name is jobvm-INSTALL-HASH, whose tag list is
//     one JobVM tag of this install with that hash, and whose group or
//     projects are not a place of the setting (Setup.Targets). A project
//     runner of a project that is now in a group of the setting is such a
//     runner too: the group runner serves the project;
//   - the token secrets of the runners that are gone: a key of the token
//     index (index.go) whose place has no runner of that name;
//   - a runner of the earlier name jobvm-INSTALL-HASH (no install ID,
//     Config.EarlierRunnerName) in a place of the setting that has the
//     runner of the current name for the same tag (PruneRenamed). An
//     earlier name in a place that the setting does not need is not
//     touched: two installs with the same name had the same earlier
//     names (review 2026-11-28 afternoon, finding 9).
//
// Plan only reads. Apply deletes one item with the runner lock and its
// fencing (Forge.PruneRunner and Forge.DeleteStaleToken). The server
// (server/gitlab_maintain.go) writes the plan as an event first, and it
// deletes an item only after it was in the plan of an earlier run.
//
// A runner of another name, a runner whose tags do not match its name and
// a runner of another env= are not runners of this install: the janitor
// never touches them.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// The kinds of a prune item.
const (
	PruneRunner = "runner" // a runner and its token secret
	PruneSecret = "secret" // a token secret with no runner
)

// The why values of a prune item.
const (
	// PruneNotNeeded: the place of the runner is not a place of the setting.
	PruneNotNeeded = "place_not_configured"
	// PruneRunnerGone: GitLab has no runner of the name in the place.
	PruneRunnerGone = "runner_gone"
	// PrunePlaceGone: GitLab does not know the place (404).
	PrunePlaceGone = "place_gone"
	// PruneRenamed: a runner of the earlier name; the runner of the
	// current name of the same tag is in the same place.
	PruneRenamed = "renamed"
)

// MaxPruneDetails limits the runner reads (GET /runners/:id) of one plan.
const MaxPruneDetails = 200

// PruneItem is one thing that the janitor deletes.
type PruneItem struct {
	Kind     string `json:"kind"`
	Runner   string `json:"runner"`
	RunnerID int64  `json:"runner_id,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Target   Target `json:"target"`
	// Secret is the token secret ID. Empty: no token secret prefix.
	Secret string `json:"secret,omitempty"`
	Why    string `json:"why"`
}

// ID names the item across janitor runs.
func (p PruneItem) ID() string {
	return p.Kind + "|" + StoreKey(p.Runner, p.Target.Type, p.Target.Path)
}

// Pruner makes the plan of the runner janitor and applies it.
type Pruner struct {
	Client *Client
	Cfg    *Config
	Forge  *Forge
	// Index is the token index. Nil: no secret items.
	Index TokenIndex
	// EnvMatch tells if a tag belongs to this install (its env= label).
	// Nil: each tag belongs to it.
	EnvMatch func(tag string) bool
}

// PrunePlan is the result of Plan.
type PrunePlan struct {
	Items []PruneItem `json:"items"`
	// Kept is the number of runners of this install that a place needs.
	Kept int `json:"kept"`
	// Notes are the parts that the plan could not read; it keeps their
	// items (no delete when the janitor cannot see).
	Notes []string `json:"notes,omitempty"`
}

// own tells if a runner is a tag set runner of this install: the name is
// the current or the earlier runner name of its one JobVM tag
// (Config.OwnRunnerName), and the tag has the env of this install.
func (p *Pruner) own(name string, tags []string) (tag string, earlier, ok bool) {
	jl, why := MapTags(tags)
	if why != "" {
		return "", false, false
	}
	earlier, ok = p.Cfg.OwnRunnerName(name, jl[0])
	if !ok || (p.EnvMatch != nil && !p.EnvMatch(jl[0])) {
		return "", false, false
	}
	return jl[0], earlier, true
}

// hasRunner tells if the place t has a runner with this name. lists keeps
// the runner lists of the plan.
func (p *Pruner) hasRunner(ctx context.Context, lists map[Target][]RunnerInfo, t Target, name string) (bool, error) {
	list, ok := lists[t]
	if !ok {
		var err error
		if list, err = p.Client.Runners(ctx, t.Type, t.Path); err != nil {
			return false, err
		}
		if lists != nil {
			lists[t] = list
		}
	}
	return slices.ContainsFunc(list, func(r RunnerInfo) bool { return r.Description == name }), nil
}

// Plan finds the items to delete. It changes nothing in GitLab or in the
// token store. An error stops the plan: the janitor deletes nothing when
// it cannot list the places of the setting.
func (p *Pruner) Plan(ctx context.Context) (*PrunePlan, error) {
	targets, err := (&Setup{Client: p.Client, Cfg: p.Cfg}).Targets(ctx)
	if err != nil {
		return nil, err
	}
	plan := &PrunePlan{Items: []PruneItem{}}
	prefix := "jobvm-" + p.Cfg.Install + "-"
	covered := map[string]bool{} // the store keys of the runner items
	placeRunners := map[Target][]RunnerInfo{}
	reads := 0
	for _, typ := range []RunnerType{GroupRunner, ProjectRunner} {
		list, more, err := p.Client.OwnRunners(ctx, typ)
		if err != nil {
			return nil, fmt.Errorf("gitlab: list the %s runners: %w", typ, err)
		}
		if more {
			plan.Notes = append(plan.Notes, fmt.Sprintf("the %s runner list has more pages than one run reads", typ))
		}
		for _, r := range list {
			if !strings.HasPrefix(r.Description, prefix) {
				continue
			}
			if reads >= MaxPruneDetails {
				plan.Notes = append(plan.Notes, fmt.Sprintf("more than %d runners of this install: the next run reads the others", MaxPruneDetails))
				break
			}
			reads++
			d, err := p.Client.Runner(ctx, r.ID)
			if err != nil {
				plan.Notes = append(plan.Notes, fmt.Sprintf("runner %d: %s", r.ID, shortErr(err)))
				continue
			}
			tag, earlier, ok := p.own(d.Description, d.TagList)
			if !ok {
				continue
			}
			places, err := p.places(ctx, typ, d)
			if err != nil {
				plan.Notes = append(plan.Notes, fmt.Sprintf("runner %d: %s", r.ID, shortErr(err)))
				continue
			}
			if len(places) == 0 {
				plan.Notes = append(plan.Notes, fmt.Sprintf("runner %d: no group or project in the answer", r.ID))
				continue
			}
			needed := slices.ContainsFunc(places, func(t Target) bool { return hasTarget(targets, t) })
			why := PruneNotNeeded
			switch {
			case earlier && !needed:
				// Maybe the runner of another install with the same name.
				plan.Notes = append(plan.Notes, fmt.Sprintf("runner %d: an earlier name in a place that the setting does not need; not deleted", r.ID))
				continue
			case earlier:
				has, err := p.hasRunner(ctx, placeRunners, places[0], p.Cfg.TagRunnerName(tag))
				if err != nil {
					plan.Notes = append(plan.Notes, fmt.Sprintf("runner %d: %s", r.ID, shortErr(err)))
					continue
				}
				if !has {
					plan.Kept++ // it keeps its jobs until jobvm setup gitlab makes the current runner
					continue
				}
				why = PruneRenamed
			case needed:
				plan.Kept++
				continue
			}
			it := PruneItem{Kind: PruneRunner, Runner: d.Description, RunnerID: d.ID, Tag: tag, Target: places[0], Why: why}
			it.Secret = p.secret(it.Runner, it.Target)
			plan.Items = append(plan.Items, it)
			covered[StoreKey(it.Runner, it.Target.Type, it.Target.Path)] = true
		}
	}
	if p.Index == nil {
		return plan, nil
	}
	keys, err := p.Index.All(ctx)
	if err != nil {
		plan.Notes = append(plan.Notes, "the token index: "+err.Error())
		return plan, nil
	}
	lists := map[Target][]RunnerInfo{}
	gone := map[Target]bool{}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		name, t, ok := ParseStoreKey(key)
		if !ok || covered[key] || !strings.HasPrefix(name, prefix) {
			continue
		}
		list, seen := lists[t]
		if !seen && !gone[t] {
			list, err = p.Client.Runners(ctx, t.Type, t.Path)
			switch {
			case IsNotFound(err):
				gone[t] = true
			case err != nil:
				plan.Notes = append(plan.Notes, fmt.Sprintf("%s: cannot list the runners: %s", t, shortErr(err)))
				continue
			default:
				lists[t] = list
			}
		}
		why := PruneRunnerGone
		if gone[t] {
			why = PrunePlaceGone
		} else if slices.ContainsFunc(list, func(r RunnerInfo) bool { return r.Description == name }) {
			continue
		}
		plan.Items = append(plan.Items, PruneItem{Kind: PruneSecret, Runner: name, Target: t, Secret: p.secret(name, t), Why: why})
	}
	return plan, nil
}

// hasTarget tells if list has t. A GitLab path ignores case.
func hasTarget(list []Target, t Target) bool {
	return slices.ContainsFunc(list, func(x Target) bool { return x.Type == t.Type && strings.EqualFold(x.Path, t.Path) })
}

func (p *Pruner) secret(name string, t Target) string {
	if p.Cfg.TokenSecretPrefix == "" {
		return ""
	}
	return TokenSecretID(p.Cfg.TokenSecretPrefix, StoreKey(name, t.Type, t.Path))
}

// places returns the places of a runner: its group (group_type), or its
// projects (project_type).
func (p *Pruner) places(ctx context.Context, typ RunnerType, d *RunnerDetail) ([]Target, error) {
	var out []Target
	if typ == GroupRunner {
		for _, g := range d.Groups {
			grp, err := p.Client.Group(ctx, strconv.FormatInt(g.ID, 10))
			if IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			out = append(out, Target{Type: GroupRunner, Path: grp.FullPath})
		}
		return out, nil
	}
	for _, pr := range d.Projects {
		if pr.PathWithNamespace != "" {
			out = append(out, Target{Type: ProjectRunner, Path: pr.PathWithNamespace})
		}
	}
	return out, nil
}

// The results of Apply.
const (
	PruneDeleted = "deleted"
	PruneSkipped = "skipped" // the runner is back (a secret item), or it changed (a runner item)
)

// Apply deletes one item with the runner lock and its fencing. A runner
// item deletes the runner of the plan (its ID) and the token secret of
// the place (Forge.PruneRunner), when the runner still has the name and
// the tag of the plan. A secret item deletes the token secret
// only when GitLab still has no runner of the name in the place
// (Forge.DeleteStaleToken).
func (p *Pruner) Apply(ctx context.Context, it PruneItem) (string, error) {
	if p.Forge == nil {
		return "", errors.New("gitlab: the runner janitor has no forge")
	}
	ft := it.Target.Forge()
	switch it.Kind {
	case PruneRunner:
		// Under the lock: the runner must still be the runner of the plan
		// (the same name and tag, a place that the setting does not need).
		err := p.Forge.PruneRunner(ctx, ft, it.Runner, it.RunnerID, func(ctx context.Context) error {
			d, err := p.Client.Runner(ctx, it.RunnerID)
			if IsNotFound(err) {
				return nil // gone: the delete of a missing runner is not an error
			}
			if err != nil {
				return err
			}
			if tag, _, ok := p.own(d.Description, d.TagList); !ok || d.Description != it.Runner || tag != it.Tag {
				return ErrNotPruned
			}
			if it.Why == PruneRenamed {
				// The current runner must still be in the place.
				has, err := p.hasRunner(ctx, nil, it.Target, p.Cfg.TagRunnerName(it.Tag))
				if err != nil {
					return err
				}
				if !has {
					return ErrNotPruned
				}
			}
			return nil
		})
		if errors.Is(err, ErrNotPruned) {
			return PruneSkipped, nil
		}
		if err != nil {
			return "", err
		}
		return PruneDeleted, nil
	case PruneSecret:
		res, err := p.Forge.DeleteStaleToken(ctx, ft, it.Runner)
		if err != nil {
			return "", err
		}
		if res == TokenRunnerBack {
			return PruneSkipped, nil
		}
		return PruneDeleted, nil
	}
	return "", fmt.Errorf("gitlab: prune item kind %q", it.Kind)
}
