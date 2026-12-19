// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import "testing"

// FuzzParse: Parse never panics on any bytes. A catalog without an
// error has the maps set. (Parse may return the catalog with an error.)
func FuzzParse(f *testing.F) {
	f.Add([]byte(``))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"presets":{"x":{}},"fleets":{"f":{}}}`))
	f.Add([]byte(`{"unknown":1}`))
	f.Add([]byte(`null`))
	f.Add([]byte(`[`))
	f.Fuzz(func(t *testing.T, b []byte) {
		c, err := Parse(b)
		if err != nil {
			return
		}
		if c == nil || c.Presets == nil || c.Fleets == nil {
			t.Fatalf("incomplete catalog: %+v", c)
		}
	})
}
