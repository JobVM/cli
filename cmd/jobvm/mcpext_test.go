// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/optimizewire"
)

// fakeClient is an MCP client on the other end of two pipes. It talks
// to a running Serve, like a real client on stdio.
type fakeClient struct {
	t    *testing.T
	w    io.WriteCloser
	r    *bufio.Scanner
	next int
}

func newFakeClient(t *testing.T, s *mcpServer) *fakeClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.Serve(ctx, inR, outW)
		outW.Close()
	}()
	t.Cleanup(func() { inW.Close(); cancel(); <-done })
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	return &fakeClient{t: t, w: inW, r: sc}
}

// call sends one request and returns the whole answer.
func (c *fakeClient) call(method string, params any) map[string]any {
	c.t.Helper()
	c.next++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.next, "method": method, "params": params})
	if _, err := c.w.Write(append(b, '\n')); err != nil {
		c.t.Fatal(err)
	}
	if !c.r.Scan() {
		c.t.Fatalf("%s: no answer: %v", method, c.r.Err())
	}
	var m map[string]any
	if err := json.Unmarshal(c.r.Bytes(), &m); err != nil {
		c.t.Fatal(err)
	}
	if int(m["id"].(float64)) != c.next {
		c.t.Fatalf("%s: answer for another request: %v", method, m)
	}
	return m
}

func (c *fakeClient) result(method string, params any) map[string]any {
	c.t.Helper()
	m := c.call(method, params)
	if m["error"] != nil {
		c.t.Fatalf("%s: error %v", method, m["error"])
	}
	return m["result"].(map[string]any)
}

func extServer(t *testing.T, doc doctorRun, emit func(context.Context, events.Event)) *mcpServer {
	t.Helper()
	sk, err := loadSkills(skillsFS)
	if err != nil {
		t.Fatal(err)
	}
	ext := &mcpExt{Skills: sk, Doctor: doc}
	g := &mcpGuard{Scope: optimizewire.ScopeRead, Ext: ext, Emit: emit}
	return &mcpServer{Call: g.Call, Version: "test", Ext: ext}
}

const doctorJSON = `{"provider":"gcp","stages":["deployed"],"ok":true,"checks":[],"note":"token=abcd1234efgh5678"}`

func okDoctor(context.Context, string, string) (json.RawMessage, error) {
	return json.RawMessage(doctorJSON), nil
}

var tasksInit = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"extensions": map[string]any{extTasks: map[string]any{}}}}

// Without --extensions the server is as before: same name, same five
// tools, no new method, no new tool.
func TestMCPExtOffByDefault(t *testing.T) {
	newFakeConsole(t)
	a, _ := optimizeTarget(context.Background(), common{}, "")
	s := &mcpServer{Call: (&mcpGuard{API: a, Scope: optimizewire.ScopeRead}).Call, Version: "test"}
	c := newFakeClient(t, s)
	init := c.result("initialize", tasksInit)
	if init["serverInfo"].(map[string]any)["name"] != "jobvm-optimize" {
		t.Errorf("initialize %v", init)
	}
	if _, ok := init["capabilities"].(map[string]any)["extensions"]; ok {
		t.Errorf("extensions offered: %v", init["capabilities"])
	}
	if n := len(c.result("tools/list", nil)["tools"].([]any)); n != 5 {
		t.Errorf("tools %d", n)
	}
	for _, m := range []string{"server/discover", "skills/list", "resources/list", "tasks/get"} {
		if e := c.call(m, map[string]any{"taskId": "x"})["error"].(map[string]any); e["code"].(float64) != rpcNoMethod {
			t.Errorf("%s: %v", m, e)
		}
	}
	if e := c.call("tools/call", map[string]any{"name": "doctor"})["error"].(map[string]any); e["code"].(float64) != rpcInvalidParams {
		t.Errorf("doctor tool %v", e)
	}
}

func TestMCPExtSkills(t *testing.T) {
	c := newFakeClient(t, extServer(t, okDoctor, nil))

	d := c.result("server/discover", nil)
	if v := d["supportedVersions"].([]any); len(v) != 1 || v[0] != extRevision {
		t.Errorf("discover %v", d)
	}
	exts := d["capabilities"].(map[string]any)["extensions"].(map[string]any)
	if _, ok := exts[extSkills]; !ok {
		t.Errorf("no skills extension: %v", exts)
	}
	if exts[extSkills].(map[string]any)["directoryRead"] != false {
		t.Errorf("directoryRead %v", exts[extSkills])
	}

	l := c.result("skills/list", nil)
	if l["resultType"] != "complete" || l["cacheScope"] != "public" {
		t.Errorf("list %v", l)
	}
	skills := l["skills"].([]any)
	if len(skills) != 1 {
		t.Fatalf("skills %v", skills)
	}
	sk := skills[0].(map[string]any)
	if sk["name"] != "install-jobvm" || sk["uri"] != "skill://install-jobvm/SKILL.md" {
		t.Errorf("skill %v", sk)
	}
	// The digest of each file is the sha256 of the bytes that skills/get
	// returns.
	for _, f := range sk["files"].([]any) {
		f := f.(map[string]any)
		g := c.result("skills/get", map[string]any{"uri": f["uri"]})
		text := g["contents"].([]any)[0].(map[string]any)["text"].(string)
		sum := sha256.Sum256([]byte(text))
		if "sha256:"+hex.EncodeToString(sum[:]) != f["digest"] || int(f["size"].(float64)) != len(text) {
			t.Errorf("%v: digest or size does not match the text", f["uri"])
		}
	}
	if !strings.Contains(sk["description"].(string), "JobVM") {
		t.Errorf("description %v", sk["description"])
	}

	// Resources: the same files for a client with no skills extension.
	if n := len(c.result("resources/list", nil)["resources"].([]any)); n != 4 {
		t.Errorf("resources %d", n)
	}
	r := c.result("resources/read", map[string]any{"uri": "skill://install-jobvm/references/gcp.md"})
	if !strings.Contains(r["contents"].([]any)[0].(map[string]any)["text"].(string), "jobvm") {
		t.Errorf("resource %v", r)
	}
	for _, uri := range []string{"skill://nope/SKILL.md", "file:///etc/passwd", "skill://install-jobvm/../../x"} {
		if e := c.call("skills/get", map[string]any{"uri": uri})["error"].(map[string]any); e["code"].(float64) != rpcInvalidParams {
			t.Errorf("%s: %v", uri, e)
		}
	}

	// The tool fallbacks give the same text.
	tl := c.result("tools/list", nil)["tools"].([]any)
	names := map[string]bool{}
	for _, x := range tl {
		names[x.(map[string]any)["name"].(string)] = true
	}
	for _, n := range []string{"list_skills", "get_skill", "doctor", "propose_change"} {
		if !names[n] {
			t.Errorf("tool %s missing", n)
		}
	}
	gs := c.result("tools/call", map[string]any{"name": "get_skill", "arguments": map[string]any{"uri": "skill://install-jobvm/SKILL.md"}})
	if gs["isError"] != false || !strings.Contains(gs["content"].([]any)[0].(map[string]any)["text"].(string), "# Install JobVM") {
		t.Errorf("get_skill %v", gs)
	}
	ls := c.result("tools/call", map[string]any{"name": "list_skills"})
	if ls["isError"] != false {
		t.Errorf("list_skills %v", ls)
	}
	bad := c.result("tools/call", map[string]any{"name": "get_skill", "arguments": map[string]any{"uri": "skill://x/SKILL.md"}})
	if bad["isError"] != true {
		t.Errorf("unknown skill %v", bad)
	}
}

func TestMCPExtDoctorTool(t *testing.T) {
	var mu sync.Mutex
	var got [][2]string
	var evs []events.Event
	doc := func(_ context.Context, stage, only string) (json.RawMessage, error) {
		mu.Lock()
		got = append(got, [2]string{stage, only})
		mu.Unlock()
		return json.RawMessage(doctorJSON), nil
	}
	emit := func(_ context.Context, ev events.Event) { mu.Lock(); evs = append(evs, ev); mu.Unlock() }
	c := newFakeClient(t, extServer(t, doc, emit))
	c.result("initialize", map[string]any{"protocolVersion": "2025-11-25"}) // no tasks: a plain result

	r := c.result("tools/call", map[string]any{"name": "doctor", "arguments": map[string]any{"stage": "preflight", "only": "pre.gcp"}})
	if r["isError"] != false || r["resultType"] != nil {
		t.Fatalf("doctor %v", r)
	}
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"ok":true`) || strings.Contains(text, "abcd1234efgh5678") {
		t.Errorf("text (secret must be scrubbed): %s", text)
	}
	r = c.result("tools/call", map[string]any{"name": "doctor"})
	if r["isError"] != false {
		t.Errorf("default stage %v", r)
	}
	// The arguments are strict: no way to ask for the workflow test.
	for _, args := range []map[string]any{{"run_test": "acme/web"}, {"stage": "rm -rf"}, {"only": "a b;c"}, {"stage": "first-job", "workflow": "x.yml"}} {
		r = c.result("tools/call", map[string]any{"name": "doctor", "arguments": args})
		if r["isError"] != true {
			t.Errorf("args %v: want an error, got %v", args, r)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != [2]string{"preflight", "pre.gcp"} || got[1] != [2]string{"deployed", ""} {
		t.Errorf("doctor calls %v", got)
	}
	// The audit event of the guard covers the extension tools.
	if len(evs) != 6 || evs[0].Name != events.OptimizerToolCall || evs[0].Details["tool"] != "doctor" || evs[2].Reason != events.Error {
		t.Errorf("audit %v", evs)
	}
}

// The doctor builds its arguments from the session, never from the
// model, and drops the excluded repositories. It never passes --run-test.
func TestDoctorViaCLIArgs(t *testing.T) {
	old := mcpDoctorCmd
	t.Cleanup(func() { mcpDoctorCmd = old })
	var args []string
	mcpDoctorCmd = func(_ context.Context, a []string, out io.Writer) (int, error) {
		args = a
		io.WriteString(out, doctorJSON)
		return 1, nil // exit 1: a FAIL check, the JSON is still good
	}
	c := common{provider: "gcp", project: "PROJECT", region: "us-central1", name: "jobvm", repos: multi{"acme/web", "acme/secret"}}
	raw, err := doctorViaCLI(c, []string{"acme/secret"})(context.Background(), "github", "gh.")
	if err != nil || string(raw) != doctorJSON {
		t.Fatalf("%v %s", err, raw)
	}
	line := strings.Join(args, " ")
	if strings.Contains(line, "secret") || strings.Contains(line, "run-test") || !strings.Contains(line, "--repo acme/web") ||
		!strings.Contains(line, "--stage github") || !strings.Contains(line, "--only gh.") {
		t.Errorf("args %s", line)
	}
	mcpDoctorCmd = func(_ context.Context, a []string, out io.Writer) (int, error) { return 2, io.ErrUnexpectedEOF }
	if _, err := doctorViaCLI(c, nil)(context.Background(), "deployed", ""); err == nil {
		t.Error("a usage error must be an error")
	}
}

func TestMCPExtDoctorTask(t *testing.T) {
	release := make(chan struct{})
	doc := func(ctx context.Context, stage, only string) (json.RawMessage, error) {
		select {
		case <-release:
			return json.RawMessage(doctorJSON), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := newFakeClient(t, extServer(t, doc, nil))
	c.result("initialize", tasksInit)

	task := c.result("tools/call", map[string]any{"name": "doctor", "arguments": map[string]any{"stage": "deployed"}})
	id, _ := task["taskId"].(string)
	if task["resultType"] != "task" || task["status"] != "working" || id == "" || task["pollIntervalMs"] == nil || task["ttlMs"] == nil {
		t.Fatalf("task %v", task)
	}
	// The client can still ask other things while the task works.
	if g := c.result("tasks/get", map[string]any{"taskId": id}); g["status"] != "working" || g["result"] != nil {
		t.Errorf("working %v", g)
	}
	close(release)
	var g map[string]any
	for i := 0; i < 100; i++ {
		if g = c.result("tasks/get", map[string]any{"taskId": id}); g["status"] != "working" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if g["status"] != "completed" {
		t.Fatalf("done %v", g)
	}
	res := g["result"].(map[string]any)
	if res["isError"] != false || !strings.Contains(res["content"].([]any)[0].(map[string]any)["text"].(string), `"ok":true`) {
		t.Errorf("result %v", res)
	}
	if e := c.call("tasks/get", map[string]any{"taskId": "t-nope"})["error"].(map[string]any); e["code"].(float64) != rpcInvalidParams {
		t.Errorf("unknown task %v", e)
	}
}

func TestMCPExtDoctorTaskMetaAndCancel(t *testing.T) {
	started := make(chan struct{})
	doc := func(ctx context.Context, stage, only string) (json.RawMessage, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	c := newFakeClient(t, extServer(t, doc, nil))
	// The 2026-07-28 revision: the capability is in the _meta of the call.
	task := c.result("tools/call", map[string]any{"name": "doctor", "_meta": map[string]any{
		"io.modelcontextprotocol/clientCapabilities": map[string]any{"extensions": map[string]any{extTasks: map[string]any{}}}}})
	id, _ := task["taskId"].(string)
	if task["resultType"] != "task" || id == "" {
		t.Fatalf("task %v", task)
	}
	<-started
	if g := c.result("tasks/cancel", map[string]any{"taskId": id}); g["status"] != "cancelled" {
		t.Errorf("cancel %v", g)
	}
	time.Sleep(50 * time.Millisecond) // the worker sees the cancel and ends
	if g := c.result("tasks/get", map[string]any{"taskId": id}); g["status"] != "cancelled" || g["result"] != nil {
		t.Errorf("after cancel %v", g)
	}
}

func TestMCPExtDoctorTaskFailed(t *testing.T) {
	doc := func(context.Context, string, string) (json.RawMessage, error) {
		return nil, toolErr("doctor_failed", "no credentials")
	}
	c := newFakeClient(t, extServer(t, doc, nil))
	c.result("initialize", tasksInit)
	id := c.result("tools/call", map[string]any{"name": "doctor"})["taskId"].(string)
	var g map[string]any
	for i := 0; i < 100; i++ {
		if g = c.result("tasks/get", map[string]any{"taskId": id}); g["status"] != "working" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// A tool error is a completed task with an error result, as for a call.
	if g["status"] != "completed" || g["result"].(map[string]any)["isError"] != true {
		t.Errorf("failed %v", g)
	}
}

// The mcp command: --extensions is off by default and on by the flag.
func TestMCPCommandExtensions(t *testing.T) {
	newFakeConsole(t)
	oldIn := mcpStdin
	t.Cleanup(func() { mcpStdin = oldIn })
	ask := func(args ...string) string {
		mcpStdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"skills/list"}` + "\n")
		var out bytes.Buffer
		if _, err := run(context.Background(), append([]string{"mcp", "--project", "proj-p1", "--audit", filepath.Join(t.TempDir(), "a")}, args...), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if out := ask(); !strings.Contains(out, "method not found") {
		t.Errorf("default: %s", out)
	}
	if out := ask("--extensions"); !strings.Contains(out, "install-jobvm") {
		t.Errorf("--extensions: %s", out)
	}
}

// The embedded skills are copies of docs/ai. Run
// "go test -run TestMCPSkillsMatchDocs -update ." to copy them again.
func TestMCPSkillsMatchDocs(t *testing.T) {
	needSourceRepo(t)
	src := map[string]string{
		"SKILL.md":              "../../../docs/ai/claude-skill/SKILL.md",
		"references/README.md":  "../../../docs/ai/README.md",
		"references/gcp.md":     "../../../docs/ai/gcp.md",
		"references/homelab.md": "../../../docs/ai/homelab.md",
	}
	for rel, from := range src {
		want, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		to := filepath.Join("skills", "install-jobvm", filepath.FromSlash(rel))
		if *update {
			if err := os.WriteFile(to, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(to)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s differs from %s: run go test -run TestMCPSkillsMatchDocs -update .", to, from)
		}
	}
}

// The rules of the Skills spec: the folder name is the skill name, a
// description exists, at most 512 files and 16 MiB.
func TestMCPSkillsSpecRules(t *testing.T) {
	sk, err := loadSkills(skillsFS)
	if err != nil || len(sk) == 0 {
		t.Fatalf("%v %v", sk, err)
	}
	for _, s := range sk {
		b, _ := skillsFS.ReadFile("skills/" + s.Name + "/SKILL.md")
		if !strings.Contains(string(b), "\nname: "+s.Name+"\n") {
			t.Errorf("%s: frontmatter name differs from the folder name", s.Name)
		}
		total := 0
		for _, f := range s.Files {
			total += f.Size
		}
		if len(s.Files) > 512 || total > 16<<20 {
			t.Errorf("%s: %d files, %d bytes", s.Name, len(s.Files), total)
		}
		for _, f := range s.Files {
			if strings.Contains(string(f.body), "ghp_") {
				t.Errorf("%s: token shape", f.URI)
			}
		}
	}
}

// Review M1: the doctor tool scrubs the strings of the document, not the
// encoded JSON, so an escape after a secret stays valid.
func TestMCPExtDoctorScrubKeepsEscapes(t *testing.T) {
	raw := `{"checks":[{"id":"x.y","reason":"GET \"https://x/a?key=abcdef\": 403","fix":"secret=abcd\" again"}]}`
	ext := &mcpExt{Doctor: func(context.Context, string, string) (json.RawMessage, error) { return json.RawMessage(raw), nil }}
	out, err := ext.call(context.Background(), "doctor", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Data struct {
			Checks []map[string]string `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatalf("envelope does not parse: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "abcdef") || strings.Contains(string(out), "abcd\\\"") || len(env.Data.Checks) != 1 {
		t.Errorf("doctor tool output:\n%s", out)
	}
}
