// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The MCP tools: the tools of the optimizer (optimizewire.Tools) and those
// of the console API (consoleapi.Tools).

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/optimizewire"
)

// mcpToolList is the list of the tools for a session with a scope, without
// the tools of the extensions (mcptool.go). A tool that changes the install is
// only in the list of the scope operate. full: with the schema of the data
// (--print-schema); else the schema of a result has only the envelope, because
// a client can send the list to the model in each session.
func mcpToolList(scope string, full bool) []mcpTool {
	out := optimizerTools()
	if scope == optimizewire.ScopeRead {
		out = slices.DeleteFunc(out, func(t mcpTool) bool { return !t.ReadOnly }) // the guard refuses them
	}
	for _, t := range consoleapi.Tools {
		if !t.ReadOnly() && !consoleapi.Allows(scope, t.Scope()) {
			continue
		}
		data := map[string]any{"type": "object"}
		if full {
			data = t.Data()
		}
		text := t.Text()
		if t.Name == "get_operations" && !consoleapi.Allows(scope, consoleapi.ScopeOperate) {
			text += " This session only reads: a person uses `jobvm control set-mode` or `jobvm jobs rerun JOB_ID` (only a failed job)."
		}
		out = append(out, mcpTool{Name: t.Name, Title: toolTitle(t.Name), Description: text, Input: shortInput(t.Name, consoleapi.InputSchema(t.Params())), Output: consoleapi.EnvelopeSchema(data),
			ReadOnly: t.ReadOnly(), Destructive: !t.ReadOnly()})
	}
	return out
}

// shortInput makes the texts of the parameters shorter that many tools have:
// the list of the tools has them in each session. It removes the older form of
// a parameter; the call still takes it. It also removes ignore_markers from
// the tools where only a small part of the answer uses it: that part tells it
// (consoleapi.RunChangeRule).
func shortInput(tool string, in map[string]any) map[string]any {
	props, _ := in["properties"].(map[string]any)
	for name, v := range props {
		p, _ := v.(map[string]any)
		switch {
		case name == "days" && props["since"] != nil:
			delete(props, name)
		case name == "ignore_markers" && (tool == "get_cost" || tool == "get_repos"):
			delete(props, name)
		case name == "limit" || name == "offset":
			text := map[string]string{"limit": "the most rows", "offset": "skip these rows"}[name]
			old, _ := p["description"].(string)
			if i := strings.Index(old, " (only part="); i > 0 {
				text += old[i:]
			}
			p["description"] = text
		case name == "canary":
			p["description"] = "show: also the test jobs of JobVM itself"
		case name == "ignore_markers":
			p["description"] = "ignore these change markers: all, or IDs with commas"
		}
		if d, ok := p["description"].(string); ok {
			p["description"] = strings.Replace(d, " (only part=", " (part=", 1)
		}
	}
	return in
}

// consoleTool runs one tool of the console API: it selects the part, checks
// the parameters and removes the excluded repositories.
func (g *mcpGuard) consoleTool(ctx context.Context, t consoleapi.Tool, args json.RawMessage) (json.RawMessage, error) {
	in := map[string]json.RawMessage{}
	if s := strings.TrimSpace(string(args)); s != "" && s != "null" {
		if json.Unmarshal(args, &in) != nil {
			return nil, toolErr("invalid_argument", "want one JSON object")
		}
	}
	part := ""
	if v, ok := in["part"]; ok && len(t.Parts) > 1 {
		if json.Unmarshal(v, &part) != nil {
			part = "?"
		}
		delete(in, "part")
	}
	looseTypes(t, in)
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	p, ok := t.Select(part, b)
	if !ok {
		return nil, toolErr("invalid_argument", "part: want one of %s", strings.Join(t.Params()[0].Enum, ", "))
	}
	spec := p.Spec
	if !consoleapi.Allows(g.Scope, spec.Scope) {
		return nil, toolErr("denied", "the scope %q cannot change the install; it needs %q, and only the person who starts jobvm mcp can set it", g.Scope, spec.Scope)
	}
	b, err = json.Marshal(withDefaults(p, in))
	if err != nil {
		return nil, err
	}
	q, err := spec.ParseJSON(b)
	if err != nil {
		return nil, err
	}
	if g.excluded(q.String("repo")) {
		return nil, toolErr("denied", "the repository is excluded")
	}
	if err := g.mayRerun(ctx, spec, q); err != nil {
		return nil, err
	}
	a := *g.API
	a.Exclude = g.Exclude
	env, err := a.feature(ctx, spec, q, "mcp")
	if err != nil {
		return nil, err
	}
	data, found, err := consoleapi.Exclude(env.Data, g.Exclude)
	if err != nil {
		return nil, errors.New(consoleAPIName + ": bad answer data")
	}
	if !found {
		return nil, toolErr("not_found", "there is no data for this ID")
	}
	env.Data = data
	if b, err = json.Marshal(env); err == nil && len(b) > consoleapi.MaxMCPBytes {
		return nil, toolErr("limit", "the result has %d bytes, and the limit is %d: use a filter or a smaller limit", len(b), consoleapi.MaxMCPBytes)
	}
	return b, err
}

// looseTypes changes the values that models often send in another JSON type:
// a job ID as a number, and a number or true as a text. The Spec checks the
// value after that.
func looseTypes(t consoleapi.Tool, in map[string]json.RawMessage) {
	for _, p := range t.Params() {
		v := string(in[p.Name])
		if v == "" || v == "null" {
			continue
		}
		var s string
		quoted := json.Unmarshal([]byte(v), &s) == nil
		switch {
		case p.Type == consoleapi.String && (v[0] == '-' || v[0] >= '0' && v[0] <= '9'):
			in[p.Name] = json.RawMessage(strconv.Quote(v))
		case p.Type != consoleapi.String && quoted && json.Valid([]byte(s)):
			in[p.Name] = json.RawMessage(s)
		}
	}
}

// withDefaults adds the defaults for an agent.
func withDefaults(p consoleapi.Part, in map[string]json.RawMessage) map[string]json.RawMessage {
	for k, v := range p.Defaults {
		if _, ok := in[k]; ok {
			continue
		}
		i := slices.IndexFunc(p.Spec.Params, func(x consoleapi.Param) bool { return x.Name == k })
		if p.Spec.Params[i].Type == consoleapi.String {
			v = strconv.Quote(v)
		}
		in[k] = json.RawMessage(v)
	}
	return in
}

// mayRerun stops a re-run in a repository that the person excluded for this
// session. The call has only the job ID, so the plan tells the repository.
// The controller checks its own list again.
func (g *mcpGuard) mayRerun(ctx context.Context, s consoleapi.Spec, q consoleapi.Query) error {
	if s.Name != consoleapi.RerunSpec.Name || s.Scope != consoleapi.ScopeOperate || len(g.Exclude) == 0 {
		return nil
	}
	pq, err := consoleapi.RerunPlanSpec.ParseJSON([]byte(`{"id":"` + q.String("id") + `"}`))
	if err != nil {
		return err
	}
	env, err := g.API.feature(ctx, consoleapi.RerunPlanSpec, pq, "mcp")
	if err != nil {
		return err
	}
	var p consoleapi.RerunPlan
	if json.Unmarshal(env.Data, &p) != nil || p.Repo == "" {
		return errors.New("the repository of the job is not known, so no re-run started")
	}
	if g.excluded(p.Repo) {
		return toolErr("not_found", "there is no data for this ID")
	}
	return nil
}
