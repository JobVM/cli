// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jsonguard

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	l := Limits{MaxBytes: 100, MaxDepth: 3, MaxContainers: 4, MaxValues: 6}
	for _, tc := range []struct {
		doc string
		ok  bool
	}{
		{`{"a":[1,2],"b":{"c":"x"}}`, true},
		{`{"s":"[[[[[[,,,,,,{{{{\"]]]"}`, true}, // brackets in a string do not count
		{`[[[[1]]]]`, false},                    // depth 4
		{`[{},{},{},{}]`, false},                // 5 containers
		{`[1,2,3,4,5,6,7]`, false},              // 7 values
		{`"` + strings.Repeat("x", 100) + `"`, false},
	} {
		err := Check(tc.doc, l)
		if (err == nil) != tc.ok {
			t.Errorf("%q: err %v, want ok %v", tc.doc, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrLimit) {
			t.Errorf("%q: err %v does not wrap ErrLimit", tc.doc, err)
		}
	}
	if err := Check([]byte(`[[1]]`), Limits{}); err != nil {
		t.Errorf("no limits: %v", err)
	}
}

func TestReader(t *testing.T) {
	doc := `{"packages":[` + strings.Repeat(`{},`, 1000) + `{}]}`
	var v struct{ Packages []struct{} }
	err := json.NewDecoder(NewReader(strings.NewReader(doc), Limits{MaxContainers: 100})).Decode(&v)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("err %v, want ErrLimit", err)
	}
	if err := json.NewDecoder(NewReader(strings.NewReader(doc), Limits{MaxContainers: 2000})).Decode(&v); err != nil || len(v.Packages) != 1001 {
		t.Fatalf("err %v, %d packages", err, len(v.Packages))
	}
	// The error stays.
	r := NewReader(strings.NewReader(doc), Limits{MaxBytes: 10})
	if _, err := io.ReadAll(r); !errors.Is(err, ErrLimit) {
		t.Fatalf("err %v", err)
	}
	if _, err := r.Read(make([]byte, 10)); !errors.Is(err, ErrLimit) {
		t.Fatalf("second read: err %v", err)
	}
}
