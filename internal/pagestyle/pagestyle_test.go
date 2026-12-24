// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pagestyle

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var tokenRE = regexp.MustCompile(`(--[a-z-]+):([^;}]+)`)

// tokens returns the custom properties of the light and the dark scheme.
func tokens(t *testing.T) (light, dark map[string]string) {
	t.Helper()
	head, rest, ok := strings.Cut(Base, "@media (prefers-color-scheme:dark){")
	block, _, ok2 := strings.Cut(rest, "}}")
	if !ok || !ok2 {
		t.Fatal("no dark block")
	}
	light, dark = map[string]string{}, map[string]string{}
	for _, m := range tokenRE.FindAllStringSubmatch(head, -1) {
		light[m[1]], dark[m[1]] = m[2], m[2]
	}
	for _, m := range tokenRE.FindAllStringSubmatch(block, -1) {
		if _, ok := light[m[1]]; !ok {
			t.Errorf("%s has no light value", m[1])
		}
		dark[m[1]] = m[2]
	}
	return light, dark
}

// luminance is the WCAG relative luminance of a token. It follows an alias.
func luminance(t *testing.T, set map[string]string, name string) float64 {
	t.Helper()
	v := set[name]
	for strings.HasPrefix(v, "var(") {
		v = set[strings.TrimSuffix(strings.TrimPrefix(v, "var("), ")")]
	}
	hex := strings.TrimPrefix(v, "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	n, err := strconv.ParseUint(hex, 16, 32)
	if err != nil || len(hex) != 6 {
		t.Fatalf("%s is not a hex color: %q", name, v)
	}
	l := 0.0
	for i, k := range []float64{0.2126, 0.7152, 0.0722} {
		c := float64(n>>(16-8*i)&255) / 255
		if c <= 0.04045 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}
		l += k * c
	}
	return l
}

// TestContrast computes the contrast of each pair that the pages use: 4.5:1
// for text, 3:1 for a control, a focus ring and a chart mark.
func TestContrast(t *testing.T) {
	pairs := []struct {
		min     float64
		fg, bgs string
	}{
		{4.5, "--fg", "--bg --surface --primary-soft --warning-soft --error-soft"},
		{4.5, "--muted", "--bg --surface --warning-soft --error-soft"},
		{4.5, "--primary", "--bg --surface --primary-soft --warning-soft --error-soft"},
		{4.5, "--on-primary", "--primary"},
		{4.5, "--success", "--bg --surface"},
		{4.5, "--warning", "--bg --surface --warning-soft"},
		{4.5, "--error", "--bg --surface --error-soft"},
		{3, "--border-control", "--bg --surface"},
		{3, "--focus", "--bg --surface"},
		{3, "--amber", "--bg"},
		{3, "--primary", "--border"}, // a bar on its track
		// The old names.
		{4.5, "--link", "--bg --card --warn-bg"},
		{4.5, "--accent-fg", "--accent"},
		{4.5, "--pass", "--bg --card"},
		{4.5, "--warn", "--bg --card --warn-bg"},
		{4.5, "--fail", "--bg --card"},
		{4.5, "--skip", "--bg --card"},
		{3, "--ctl", "--bg --card"},
	}
	light, dark := tokens(t)
	for scheme, set := range map[string]map[string]string{"light": light, "dark": dark} {
		for _, p := range pairs {
			for _, bg := range strings.Fields(p.bgs) {
				a, b := luminance(t, set, p.fg), luminance(t, set, bg)
				r := (max(a, b) + 0.05) / (min(a, b) + 0.05)
				t.Logf("%s %s on %s: %.2f", scheme, p.fg, bg, r)
				if r < p.min {
					t.Errorf("%s: %s on %s is %.2f:1, want %.1f:1", scheme, p.fg, bg, r, p.min)
				}
			}
		}
	}
}

// TestTokensOnly: a rule uses a token, not a color value, so a page follows
// the dark scheme. Each token that a rule or the logo uses exists.
func TestTokensOnly(t *testing.T) {
	light, _ := tokens(t)
	_, rules, _ := strings.Cut(Base, "@media (pointer:coarse)")
	if m := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`).FindString(rules + Logo); m != "" {
		t.Errorf("a color value outside of the tokens: %s", m)
	}
	for _, m := range regexp.MustCompile(`var\((--[a-z-]+)\)`).FindAllStringSubmatch(Base, -1) {
		if light[m[1]] == "" {
			t.Errorf("no token %s", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`class="([^"]+)"`).FindAllStringSubmatch(Logo, -1) {
		if !strings.Contains(Base, "."+m[1]+"{fill:var(") {
			t.Errorf("no rule for the class %s of the logo", m[1])
		}
	}
}
