// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

import "testing"

// FuzzParseJobHook: ParseJobHook never panics on any body. When it
// accepts a body, the project ID is set from the project object when the
// top level has none, and Path and Action never panic.
func FuzzParseJobHook(f *testing.F) {
	f.Add([]byte(`{"object_kind":"build","build_status":"pending","project_id":5,"project_name":"a / b","project":{"id":7,"path_with_namespace":"a/b"}}`))
	f.Add([]byte(`{"project":{"id":7}}`))
	f.Add([]byte(`null`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`{"project_id":"x"}`))
	f.Add([]byte(`{"project_name":" /  / "}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		j, err := ParseJobHook(body)
		if err != nil {
			if j != nil {
				t.Fatal("error with a hook")
			}
			return
		}
		if j == nil {
			t.Fatal("no error and no hook")
		}
		if j.ProjectID == 0 && j.Project.ID != 0 {
			t.Fatalf("project id not taken from the project: %+v", j)
		}
		_ = j.Path()
		_ = Action(j.BuildStatus)
	})
}

// FuzzParseConfig: ParseConfig never panics.
func FuzzParseConfig(f *testing.F) {
	f.Add(``)
	f.Add(`null`)
	f.Add(`{}`)
	f.Add(`{"url":"https://gitlab.example.com"}`)
	f.Add(`[1]`)
	f.Fuzz(func(t *testing.T, s string) {
		c, err := ParseConfig(s)
		if err != nil && c != nil {
			t.Fatal("error with a config")
		}
	})
}

// FuzzParseStoreKey: ParseStoreKey never panics. A key that it accepts
// is the StoreKey of the parts that it returns.
func FuzzParseStoreKey(f *testing.F) {
	f.Add("runner|project|group/proj")
	f.Add("a|group|g|x")
	f.Add("||")
	f.Add("a|other|b")
	f.Add("")
	f.Fuzz(func(t *testing.T, key string) {
		name, tg, ok := ParseStoreKey(key)
		if !ok {
			return
		}
		if name == "" || tg.Path == "" {
			t.Fatalf("empty part: %q %+v", name, tg)
		}
		if got := StoreKey(name, tg.Type, tg.Path); got != key {
			t.Fatalf("round trip: %q -> %q", key, got)
		}
	})
}
