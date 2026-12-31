// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	yaml "go.yaml.in/yaml/v3"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/optimizewire"
	scrubpkg "github.com/jobvm/cli/internal/scrub"
)

// The IDs of the MCP extensions (https://modelcontextprotocol.io/extensions).
// Skills, tasks and events need the revision 2026-07-28. Apps also works
// with initialize.
const (
	extApps   = "io.modelcontextprotocol/ui"
	extSkills = "io.modelcontextprotocol/skills"
	extTasks  = "io.modelcontextprotocol/tasks"
	extEvents = "io.modelcontextprotocol/events"

	skillURIScope = "skill://"
)

//go:embed skills
var skillsFS embed.FS

// skillFile is one file of a skill, in the form of the manifest.
type skillFile struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
	path   string
	body   []byte
}

// skill is one embedded skill: an entry of skills/list.
type skill struct {
	URI         string         `json:"uri"` // of SKILL.md
	Frontmatter map[string]any `json:"frontmatter"`
	Resources   []skillFile    `json:"resources"`
	name        string
}

func (s skill) description() string { d, _ := s.Frontmatter["description"].(string); return d }

// frontmatter reads the YAML block at the start of a SKILL.md.
func frontmatter(b []byte) (map[string]any, error) {
	rest, ok := bytes.CutPrefix(b, []byte("---\n"))
	head, _, ok2 := bytes.Cut(rest, []byte("\n---\n"))
	if !ok || !ok2 {
		return nil, errors.New("SKILL.md needs a YAML block at its start")
	}
	var m map[string]any
	if err := yaml.Unmarshal(head, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// loadSkills reads the skills of fsys (folder "skills") and builds the
// manifests from the bytes. The text has no build version, so a digest
// changes only when the text changes: a host asks for a new approval then.
func loadSkills(fsys fs.FS) ([]skill, error) {
	dirs, err := fs.ReadDir(fsys, "skills")
	if err != nil {
		return nil, err
	}
	var out []skill
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		sk := skill{name: d.Name(), URI: skillURIScope + d.Name() + "/SKILL.md"}
		err := fs.WalkDir(fsys, path.Join("skills", d.Name()), func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			b, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			rel := strings.TrimPrefix(p, "skills/"+d.Name()+"/")
			sum := sha256.Sum256(b)
			sk.Resources = append(sk.Resources, skillFile{URI: skillURIScope + d.Name() + "/" + rel, Digest: "sha256:" + hex.EncodeToString(sum[:]),
				Size: len(b), path: rel, body: b})
			if rel == "SKILL.md" {
				sk.Frontmatter, err = frontmatter(b)
			}
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("skill %s: %w", d.Name(), err)
		}
		if sk.description() == "" || sk.Frontmatter["name"] != d.Name() {
			return nil, fmt.Errorf("skill %s: SKILL.md needs a description and the name of its folder", d.Name())
		}
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// doctorRun runs the doctor of the session for one stage and returns its
// JSON. It never runs the first-job test (--run-test).
type doctorRun func(ctx context.Context, stage, only string) (json.RawMessage, error)

// mcpExt has the extensions of MCP (skills, apps, tasks, events), the
// doctor, and the tools that stand in for the skills.
type mcpExt struct {
	Skills []skill
	Doctor doctorRun
	Events *eventServer // nil: no events
	// All is set by --extensions: each client also gets the tools
	// list_skills, get_skill and doctor. Without it, a client gets only the
	// extensions that it can negotiate.
	All bool
	// Exclude are the repositories of --exclude.
	Exclude []string
}

var doctorStages = []string{"preflight", "deployed", "github", "first-job", "all"}

var onlyRe = regexp.MustCompile(`^[a-z0-9.,-]{1,100}$`)

// tools are the tools of the extensions.
func (e *mcpExt) tools() []mcpTool {
	return []mcpTool{
		{Name: "doctor", Title: "Check the JobVM install", ReadOnly: true,
			Description: "Run the JobVM doctor for one stage. Each problem has its effect, the items (worst first) and the steps to do. Read only: it starts no workflow run. It can take a minute.",
			Input: map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
				"stage": map[string]any{"type": "string", "enum": doctorStages, "default": "deployed"},
				"only":  map[string]any{"type": "string", "description": "check ID prefixes, comma list"}}}},
		{Name: "list_skills", Title: "List the JobVM skills", ReadOnly: true,
			Description: "List the JobVM skills (install, failed jobs, cost) with their digests. The same text as the skills extension.",
			Input:       map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}},
		{Name: "get_skill", Title: "Read a JobVM skill", ReadOnly: true,
			Description: "Return one file of a JobVM skill by its skill:// URI.",
			Input: map[string]any{"type": "object", "required": []string{"uri"}, "additionalProperties": false,
				"properties": map[string]any{"uri": map[string]any{"type": "string", "description": "for example skill://install-jobvm/SKILL.md"}}}},
	}
}

func (e *mcpExt) has(tool string) bool {
	return slices.ContainsFunc(e.tools(), func(t mcpTool) bool { return t.Name == tool })
}

// input is the schema of the arguments of a tool.
func (e *mcpExt) input(tool string) map[string]any {
	for _, t := range e.tools() {
		if t.Name == tool {
			return t.Input
		}
	}
	return nil
}

// offers tells if a client gets a tool of the extensions. The list for a
// modern client has the doctor. A legacy client gets the tools that it had
// before, and the tools of the extensions only with --extensions.
func (e *mcpExt) offers(r mcpRequest, tool string) bool {
	return e.All || r.Modern && tool == "doctor"
}

func (e *mcpExt) find(uri string) (*skillFile, bool) {
	for i := range e.Skills {
		for j := range e.Skills[i].Resources {
			if e.Skills[i].Resources[j].URI == uri {
				return &e.Skills[i].Resources[j], true
			}
		}
	}
	return nil, false
}

// call runs one extension tool and returns an envelope.
func (e *mcpExt) call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	var data any
	switch tool {
	case "list_skills":
		data = map[string]any{"skills": e.Skills}
	case "get_skill":
		var in struct {
			URI string `json:"uri"`
		}
		if err := strictJSON(args, &in); err != nil {
			return nil, toolErr("bad_args", "%v", err)
		}
		f, ok := e.find(in.URI)
		if !ok {
			return nil, toolErr("not_found", "no skill file %q", toolName(in.URI))
		}
		data = map[string]any{"uri": f.URI, "digest": f.Digest, "text": string(f.body)}
	case "doctor":
		in := struct {
			Stage string `json:"stage"`
			Only  string `json:"only"`
		}{Stage: "deployed"}
		if err := strictJSON(args, &in); err != nil {
			return nil, toolErr("bad_args", "%v", err)
		}
		if !slices.Contains(doctorStages, in.Stage) {
			return nil, toolErr("bad_args", "stage: want one of %s", strings.Join(doctorStages, ", "))
		}
		if in.Only != "" && !onlyRe.MatchString(in.Only) {
			return nil, toolErr("bad_args", "only: want check ID prefixes")
		}
		if e.Doctor == nil {
			return nil, toolErr("unavailable", "the doctor is not set up in this session")
		}
		raw, err := e.Doctor(ctx, in.Stage, in.Only)
		if err != nil {
			return nil, err
		}
		raw, _, err = consoleapi.Exclude(raw, e.Exclude)
		if err != nil {
			return nil, toolErr("doctor_failed", "the doctor gave no JSON")
		}
		// Scrub the strings, not the encoded text: a rule can cut an
		// escape and break the JSON.
		clean, err := scrubpkg.JSON(raw)
		if err != nil {
			return nil, toolErr("doctor_failed", "the doctor gave no JSON")
		}
		data = json.RawMessage(clean)
	default:
		return nil, toolErr("unknown_tool", "no tool %q", toolName(tool))
	}
	return json.Marshal(map[string]any{"tool": tool, "api_version": "v1", "provenance": "jobvm-cli", "suspicious_content": tool == "doctor" && consoleapi.SuspiciousData(data), "data": data})
}

func strictJSON(args json.RawMessage, v any) error {
	if t := bytes.TrimSpace(args); len(t) == 0 || string(t) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("arguments: %v", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("arguments: unexpected trailing data")
	}
	return nil
}

// mcpDoctorCmd is the doctor command. Tests replace it.
var mcpDoctorCmd = doctor

// doctorViaCLI builds a doctorRun that calls the doctor command with the
// session flags. The repositories of --exclude are removed first.
func doctorViaCLI(c common, exclude []string) doctorRun {
	return func(ctx context.Context, stage, only string) (json.RawMessage, error) {
		args := []string{"--json", "--stage", stage, "--provider", c.provider, "--project", c.project, "--region", c.region, "--name", c.name}
		for _, r := range c.repos {
			if !optimizewire.RepoIn(exclude, r) {
				args = append(args, "--repo", r)
			}
		}
		if only != "" {
			args = append(args, "--only", only)
		}
		var buf bytes.Buffer
		code, err := mcpDoctorCmd(ctx, args, &buf)
		if err != nil && code != 1 {
			return nil, toolErr("doctor_failed", "%v", err)
		}
		if !json.Valid(buf.Bytes()) {
			return nil, toolErr("doctor_failed", "the doctor gave no JSON (exit %d)", code)
		}
		return buf.Bytes(), nil
	}
}
