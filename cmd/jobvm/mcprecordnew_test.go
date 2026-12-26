// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// A recorded session of an older client gives the same answers as before, with
// new tools and one more addition: a client of 2025-06-18 or newer gets the title of a tool.
func TestMCPOldClientRecorded(t *testing.T) {
	for _, v := range oldVersions {
		for _, ext := range []bool{false, true} {
			s := &mcpServer{Version: "test", Call: recordedCall}
			if ext {
				s.Ext = &mcpExt{Events: &eventServer{}}
			}
			var out bytes.Buffer
			if err := s.Serve(context.Background(), strings.NewReader(oldClientInput(t, v)), &out); err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(oldClientFile(v))
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(strings.TrimSpace(out.String()), "\n")
			lines := strings.Split(strings.TrimSpace(string(want)), "\n")
			if len(got) != len(lines) {
				t.Fatalf("%s: %d answers, want %d", v, len(got), len(lines))
			}
			for i := range got {
				if g := dropNew(t, got[i], true, v >= "2025-06-18"); g != dropNew(t, lines[i], false, false) {
					t.Errorf("%s, extensions %v, answer %d:\n got %s\nwant %s", v, ext, i, g, lines[i])
				}
			}
		}
	}
}

// oldTools is the number of the tools in the recorded list. New tools come
// after them.
const oldTools = 5

// dropNew gives the message with sorted keys. now: without the new tools and
// the titles, which exist only when titles is true.
func dropNew(t *testing.T, line string, now, titles bool) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatal(err)
	}
	res, _ := m["result"].(map[string]any)
	if res["instructions"] != nil { // the text can change with each version
		res["instructions"] = "text"
	}
	if cs, ok := res["content"].([]any); ok { // the order of the keys can change
		for _, c := range cs {
			var v any
			if json.Unmarshal([]byte(c.(map[string]any)["text"].(string)), &v) == nil {
				c.(map[string]any)["text"] = v
			}
		}
	}
	if ts, ok := res["tools"].([]any); ok { // the texts too
		for _, x := range ts[:oldTools] {
			delete(x.(map[string]any), "description")
			if in, _ := x.(map[string]any)["inputSchema"].(map[string]any); in != nil {
				// The type and the bounds of limit stay: an old call is still correct.
				if l, _ := in["properties"].(map[string]any)["limit"].(map[string]any); l != nil {
					delete(l, "description")
					delete(l, "default")
				}
			}
		}
	}
	if ts, ok := res["tools"].([]any); ok && now {
		res["tools"] = ts[:oldTools]
		for _, x := range ts[:oldTools] {
			tool := x.(map[string]any)
			if (tool["title"] != nil) != titles {
				t.Errorf("tool %v: title %v", tool["name"], tool["title"])
			}
			delete(tool, "title")
			if in, ok := tool["inputSchema"].(map[string]any); ok { // a new parameter that is not required
				if p, ok := in["properties"].(map[string]any); ok {
					delete(p, "ignore_markers")
					if tool["name"] == "list_findings" {
						delete(p, "sort")
					}
				}
			}
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}
