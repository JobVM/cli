// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"
)

// secretHasValue counts a secret with no enabled version as no token
// (security review 2026-11-28, finding 11). It reads the version list,
// never a value.
func TestSecretHasValue(t *testing.T) {
	f := newFake()
	base := secretsAPI + "projects/p1/secrets/"
	f.set("GET", base+"has/versions", map[string]any{"versions": []any{map[string]any{"name": "v/1"}}})
	f.set("GET", base+"empty/versions", map[string]any{})
	f.set("GET", base+"broken/versions", &HTTPError{Code: 403, Msg: "denied"})
	cases := []struct {
		id      string
		want    bool
		wantErr bool
	}{
		{"has", true, false},
		{"empty", false, false},
		{"missing", false, false},
		{"broken", false, true},
	}
	for _, c := range cases {
		got, err := secretHasValue(context.Background(), f, "projects/p1/secrets/"+c.id)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%s: %v %v, want %v (error %v)", c.id, got, err, c.want, c.wantErr)
		}
	}
	for _, call := range f.calls {
		if strings.Contains(call, ":access") {
			t.Errorf("a value read: %s", call)
		}
	}
}
