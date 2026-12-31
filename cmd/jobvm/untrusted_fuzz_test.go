// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// FuzzMainTF reads any main.tf text. A comment, a heredoc and another
// block before the module must not change the values. The values must be
// the values of a main.tf with only them.
func FuzzMainTF(f *testing.F) {
	for _, s := range []string{
		`module "jobvm" {` + "\n  project_id = \"acme-1\"\n  region = \"us-central1\"\n}\n",
		`module "jobvm" {` + "\n  worker_pools = [{\n    name = \"x\"\n  }]\n  /* name = \"c\" */\n  name = \"${var.x[\"}\"]}\"\n}\n",
		"/*\nmodule \"jobvm\" {\n  project_id = \"old\"\n}\n*/\nmodule \"jobvm\" {\n  project_id = \"new\"\n}\n",
		`module "jobvm" {` + "\n  x = <<-EOT\n  name = \"h\"\n  EOT\n  name = \"n\"",
		`module "jobvm" {` + "\n\"" + strings.Repeat(`${"`, 50),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v := mainTFValues(s)
		if n := strings.Count(s, "\n/*") + strings.Count(s, "*/"); n == 0 && !strings.Contains(s, "<<") {
			old := "/*\nmodule \"jobvm\" {\n  project_id = \"old\"\n}\n*/\nresource \"x\" \"y\" {\n  region = \"z\"\n}\n"
			if got := mainTFValues(old + s); got != v {
				t.Fatalf("a comment and a block before the module change %+v to %+v", v, got)
			}
		}
		if v == (tfValues{}) {
			return
		}
		var b strings.Builder
		b.WriteString("module \"jobvm\" {\n")
		for _, kv := range [][2]string{{"project_id", v.Project}, {"region", v.Region}, {"name", v.Name}} {
			if strings.ContainsAny(kv[1], "\\\n\r\"") || strings.Contains(kv[1], "${") || strings.Contains(kv[1], "%{") {
				return
			}
			if kv[1] != "" {
				b.WriteString("  " + kv[0] + " = \"" + kv[1] + "\"\n")
			} else {
				b.WriteString("  " + kv[0] + " = var.x\n")
			}
		}
		b.WriteString("}\n")
		if got := mainTFValues(b.String()); got != v {
			t.Fatalf("%+v written and read again is %+v", v, got)
		}
	})
}

// FuzzMCP sends any text to the MCP server. Each answer is one line of
// JSON-RPC, each request with an ID gets one answer, and the server serves
// the next message after a bad one.
func FuzzMCP(f *testing.F) {
	for _, s := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"x","capabilities":{"extensions":{"io.modelcontextprotocol/tasks":{}}}}}`,
		`{"jsonrpc":"2.0","id":"a","method":"tools/list"}` + "\n" + `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"doctor","arguments":{"stage":"deployed"},"task":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_findings","arguments":null}}`,
		`{"jsonrpc":"2.0","id":{"a":[1e999]},"method":"resources/read","params":{"uri":"skill://../../x"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/list","params":[]}`,
		`{"jsonrpc":"2.0","id":5,"method":"tasks/get","params":{"taskId":"x"}}`,
		`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, "\r\n\x00", `{"id":1}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		s := extServer(t, okDoctor, nil)
		s.Call = func(_ context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
			if len(args) > 0 && !json.Valid(args) {
				t.Errorf("tool %q got bad JSON %q", name, args)
			}
			if len(name)%2 == 0 {
				return nil, errors.New(name)
			}
			return json.RawMessage(`{"ok":true}`), nil
		}
		want := 1 // the last ping
		for _, line := range bytes.Split(in, []byte("\n")) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var m rpcMsg
			if len(line) <= maxMessage && trimmed[0] == '{' && json.Unmarshal(trimmed, &m) == nil && len(m.ID) == 0 && m.JSONRPC == "2.0" {
				continue
			}
			want++
		}
		var out bytes.Buffer
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := s.Serve(ctx, bytes.NewReader(append(append([]byte{}, in...), "\n{\"jsonrpc\":\"2.0\",\"id\":\"last\",\"method\":\"ping\"}\n"...)), &out); err != nil {
			t.Fatalf("the session ended: %v", err)
		}
		n, last := 0, ""
		sc := bufio.NewScanner(&out)
		sc.Buffer(nil, 64<<20)
		for sc.Scan() {
			n++
			last = sc.Text()
			var a struct {
				JSONRPC string           `json:"jsonrpc"`
				ID      json.RawMessage  `json:"id"`
				Result  *json.RawMessage `json:"result"`
				Error   *rpcErr          `json:"error"`
			}
			if err := json.Unmarshal(sc.Bytes(), &a); err != nil || a.JSONRPC != "2.0" || len(a.ID) == 0 || (a.Result == nil) == (a.Error == nil) {
				t.Fatalf("answer %q: %v", last, err)
			}
		}
		if n != want || !strings.Contains(last, `"last"`) {
			t.Fatalf("%d answers, want %d; the last is %q", n, want, last)
		}
	})
}
