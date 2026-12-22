// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/optimizewire"
	scrubpkg "github.com/jobvm/cli/internal/scrub"
)

// The MCP extension IDs and the protocol revision of the extensions
// (the design notes).
const (
	extSkills     = "io.modelcontextprotocol/skills"
	extTasks      = "io.modelcontextprotocol/tasks"
	extRevision   = "2026-07-28"
	skillURIScope = "skill://"
)

//go:embed skills
var skillsFS embed.FS

// skillFile is one file of a skill.
type skillFile struct {
	Path   string `json:"path"`
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
	Mime   string `json:"mimeType"`
	body   []byte
}

// skill is one embedded skill with its manifest.
type skill struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	URI         string      `json:"uri"`
	Digest      string      `json:"digest"`
	Size        int         `json:"size"`
	Files       []skillFile `json:"files"`
}

var skillDescRe = regexp.MustCompile(`(?m)^description:\s*(.+)$`)

// loadSkills reads the skills of fsys (folder "skills") and builds the
// manifest from the bytes. The digest of a skill is the digest of its
// SKILL.md. The text has no build version, so a digest changes only
// when the text changes.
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
		sk := skill{Name: d.Name(), URI: skillURIScope + d.Name() + "/SKILL.md"}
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
			f := skillFile{Path: rel, URI: skillURIScope + d.Name() + "/" + rel, Digest: "sha256:" + hex.EncodeToString(sum[:]),
				Size: len(b), Mime: "text/markdown", body: b}
			sk.Files = append(sk.Files, f)
			if rel == "SKILL.md" {
				sk.Digest, sk.Size = f.Digest, f.Size
				if m := skillDescRe.FindSubmatch(b); m != nil {
					sk.Description = strings.TrimSpace(string(m[1]))
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if sk.Digest == "" || sk.Description == "" {
			return nil, fmt.Errorf("skill %s: SKILL.md needs a description", d.Name())
		}
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// doctorRun runs the doctor of the session for one stage and returns its
// JSON. It never runs the first-job test (--run-test).
type doctorRun func(ctx context.Context, stage, only string) (json.RawMessage, error)

// mcpExt is the opt-in part of jobvm mcp (--extensions): the Skills
// and Tasks extensions of MCP, and the tools that stand in for the
// skills in a client without the extension.
type mcpExt struct {
	Skills []skill
	Doctor doctorRun
}

var doctorStages = []string{"preflight", "deployed", "github", "first-job", "all"}

var onlyRe = regexp.MustCompile(`^[a-z0-9.,-]{1,100}$`)

// toolSpecs are the tools that the extension adds.
func (e *mcpExt) toolSpecs() []map[string]any {
	ro := map[string]any{"readOnlyHint": true, "destructiveHint": false, "openWorldHint": false}
	return []map[string]any{
		{"name": "list_skills", "description": "List the JobVM skills (install, doctor) with their digests. Same text as the skills extension.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}, "annotations": ro},
		{"name": "get_skill", "description": "Return one file of a JobVM skill by its skill:// URI.",
			"inputSchema": map[string]any{"type": "object", "required": []string{"uri"}, "additionalProperties": false,
				"properties": map[string]any{"uri": map[string]any{"type": "string", "description": "for example skill://install-jobvm/SKILL.md"}}}, "annotations": ro},
		{"name": "doctor", "description": "Run the JobVM doctor of this session for one stage and return its JSON. Read only: it never starts a workflow run. A client that supports MCP tasks gets a task and polls it.",
			"inputSchema": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
				"stage": map[string]any{"type": "string", "enum": doctorStages, "default": "deployed"},
				"only":  map[string]any{"type": "string", "description": "check ID prefixes, comma list"}}}, "annotations": ro},
	}
}

func (e *mcpExt) has(tool string) bool {
	return slices.Contains([]string{"list_skills", "get_skill", "doctor"}, tool)
}

func (e *mcpExt) find(uri string) (*skillFile, bool) {
	for i := range e.Skills {
		for j := range e.Skills[i].Files {
			if e.Skills[i].Files[j].URI == uri {
				return &e.Skills[i].Files[j], true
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
	return json.Marshal(map[string]any{"tool": tool, "api_version": "v1", "provenance": "jobvm-cli", "data": data})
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

// ---- Tasks ----

// mcpTask is the state of one long tool call. The store is in memory:
// the doctor is read only, so a lost task costs a new call. The durable
// store of the write scope is in the design (sec. 6.3).
type mcpTask struct {
	ID      string
	Status  string // working, completed, failed, cancelled
	Created time.Time
	Result  map[string]any
	Err     string
	cancel  context.CancelFunc
}

type taskStore struct {
	mu sync.Mutex
	m  map[string]*mcpTask
}

const (
	taskTTLms  = 3600000
	taskPollMs = 2000
)

// start runs run in the background and returns the new task.
func (ts *taskStore) start(ctx context.Context, run func(context.Context) (map[string]any, error)) *mcpTask {
	var b [12]byte
	_, _ = io.ReadFull(rand.Reader, b[:])
	cctx, cancel := context.WithCancel(ctx)
	t := &mcpTask{ID: "t-" + hex.EncodeToString(b[:]), Status: "working", Created: time.Now(), cancel: cancel}
	ts.mu.Lock()
	if ts.m == nil {
		ts.m = map[string]*mcpTask{}
	}
	for id, o := range ts.m { // drop the expired tasks
		if time.Since(o.Created) > taskTTLms*time.Millisecond {
			delete(ts.m, id)
		}
	}
	ts.m[t.ID] = t
	ts.mu.Unlock()
	go func() {
		res, err := run(cctx)
		ts.mu.Lock()
		defer ts.mu.Unlock()
		switch {
		case t.Status == "cancelled":
		case err != nil:
			t.Status, t.Err = "failed", err.Error()
		default:
			t.Status, t.Result = "completed", res
		}
	}()
	return t
}

// view is the task as the client sees it.
func (ts *taskStore) view(id string) (map[string]any, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.m[id]
	if !ok {
		return nil, false
	}
	return t.viewLocked(), true
}

func (t *mcpTask) viewLocked() map[string]any {
	v := map[string]any{"resultType": "task", "taskId": t.ID, "status": t.Status, "ttlMs": taskTTLms, "pollIntervalMs": taskPollMs,
		"createdAt": t.Created.UTC().Format(time.RFC3339)}
	switch t.Status {
	case "completed":
		v["result"] = t.Result
	case "failed":
		v["error"] = map[string]any{"code": -32603, "message": t.Err}
	}
	return v
}

func (ts *taskStore) cancel(id string) (map[string]any, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.m[id]
	if !ok {
		return nil, false
	}
	if t.Status == "working" {
		t.Status = "cancelled"
		t.cancel()
	}
	return t.viewLocked(), true
}
