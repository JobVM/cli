// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/optimizewire"
)

func TestMaskSensitiveTable(t *testing.T) {
	h := sha256.Sum256([]byte(`"s3"`))
	masked := "sensitive:" + hex.EncodeToString(h[:])
	tests := []struct {
		name    string
		v, mask any
		want    any
	}{
		{"false mask", "a", false, "a"},
		{"true mask", "s3", true, masked},
		{"object", map[string]any{"a": "s3", "b": "x"}, map[string]any{"a": true},
			map[string]any{"a": masked, "b": "x"}},
		{"object mask on scalar", "x", map[string]any{"a": true}, "x"},
		{"list short mask", []any{"s3", "y"}, []any{true}, []any{masked, "y"}},
		{"list mask on scalar", 5, []any{true}, 5},
		{"unknown mask type", "x", "str", "x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := maskSensitive(tt.v, tt.mask); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestChangeTextTable(t *testing.T) {
	tests := []struct {
		ch   optimizewire.Change
		want string
	}{
		{optimizewire.Change{From: "a", To: "b"}, "a -> b"},
		{optimizewire.Change{To: "b"}, "b"},
		{optimizewire.Change{Kind: "k", Where: "w"}, "k: w"},
		{optimizewire.Change{Kind: "k"}, "k"},
	}
	for _, tt := range tests {
		if got := changeText(tt.ch); got != tt.want {
			t.Errorf("changeText(%+v) = %q, want %q", tt.ch, got, tt.want)
		}
	}
}

func TestSmallFormattersTable(t *testing.T) {
	if got := quoteOrDash(""); got != "-" {
		t.Errorf("quoteOrDash empty = %q", got)
	}
	if got := quoteOrDash("a\nb"); got != `"a\nb"` {
		t.Errorf("quoteOrDash = %q", got)
	}
	if got := historyMode("not-a-mode"); got != `"not-a-mode"` {
		t.Errorf("historyMode unknown = %q", got)
	}
	for in, want := range map[float64]string{3: "3", 2.5: "2.5", 0: "0"} {
		if got := fmtNum(in); got != want {
			t.Errorf("fmtNum(%v) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[any]string{"s": "s", 1.5: "1.5", json.Number("7"): "7", true: ""} {
		if got := str(in); got != want {
			t.Errorf("str(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestArchiveAddJSON(t *testing.T) {
	a := &archive{}
	a.addJSON("ok.json", map[string]int{"a": 1})
	a.addJSON("bad.json", make(chan int))
	if len(a.files) != 1 || a.files[0].name != "ok.json" {
		t.Fatalf("files = %+v", a.files)
	}
	if !strings.Contains(string(a.files[0].data), `"a": 1`) {
		t.Errorf("data = %q", a.files[0].data)
	}
	if len(a.notes) != 1 || !strings.Contains(a.notes[0], "bad.json") {
		t.Errorf("notes = %v", a.notes)
	}
}
