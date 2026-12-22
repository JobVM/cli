// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"strings"
	"testing"
)

// fill returns n characters. The tests build each token here: a secret
// scanner of a Git host must not find one in this file.
func fill(set string, n int) string { return strings.Repeat(set, n/len(set)+1)[:n] }

// A token with a clear prefix goes with no key before it, wherever it is.
func TestTextBareTokens(t *testing.T) {
	const mixed, digits = "aB3dE5fG7h", "1234567890"
	for name, tok := range map[string]string{
		"GitHub, classic":        "ghp_" + fill(mixed, 36),
		"GitHub, OAuth":          "gho_" + fill(mixed, 36),
		"GitHub, user":           "ghu_" + fill(mixed, 36),
		"GitHub, installation":   "ghs_" + fill(mixed, 36),
		"GitHub, installation 2": "ghs_12345_eyJ" + fill(mixed, 20) + ".eyJ" + fill(mixed, 40) + "." + fill(mixed+"-_", 60),
		"GitHub, refresh":        "ghr_" + fill(mixed, 76),
		"GitHub, fine-grained":   "github_pat_" + fill(mixed, 22) + "_" + fill(mixed, 59),
		"GitLab":                 "glpat-" + fill(mixed, 20),
		"AWS key":                "AKIA" + fill("ABC2DEF7", 16),
		"AWS session key":        "ASIA" + fill("ABC2DEF7", 16),
		"Google API key":         "AIza" + fill(mixed+"-_", 35),
		"Google client secret":   "GOCSPX-" + fill(mixed+"-_", 28),
		"Google access token":    "ya29." + fill(mixed+"-_", 100),
		"Google refresh token":   "1//0" + fill(mixed+"-_", 60),
		"Slack bot":              "xoxb-" + fill(digits, 12) + "-" + fill(digits, 13) + "-" + fill(mixed, 24),
		"Slack user":             "xoxp-" + fill(digits, 12) + "-" + fill(digits, 12) + "-" + fill(mixed, 32),
		"Slack rotation":         "xoxe.xoxp-1-" + fill(mixed, 100),
		"Slack refresh":          "xoxe-1-" + fill(mixed, 100),
		"Slack app":              "xapp-1-A" + fill(digits, 10) + "-" + fill(digits, 13) + "-" + fill("0a1b", 64),
		"Slack cookie":           "xoxd-" + fill(mixed, 20) + "%2B" + fill(mixed, 40) + "%3D",
		"Stripe secret":          "sk_live_" + fill(mixed, 24),
		"Stripe test":            "sk_test_" + fill(mixed, 99),
		"Stripe restricted":      "rk_live_" + fill(mixed, 24),
		"Stripe webhook":         "whsec_" + fill(mixed, 32),
		"npm":                    "npm_" + fill(mixed, 36),
	} {
		for _, form := range []string{
			"%", "clone with % now", "(%)", `"%"`, "a,%,b", "https://host/x?v=%&y=1", "x-access-token%3A%", "a_%", "v=%",
			`{"msg":"line 1\n%\nline 3"}`, "\x1b[32m%\x1b[0m", "%\n%",
		} {
			in := form
			if i := strings.LastIndex(in, "%"); strings.Contains(in, "%3A") {
				in = in[:i] + tok
			} else {
				in = strings.ReplaceAll(in, "%", tok)
			}
			out := Text(in)
			if strings.Contains(out, tok) || strings.Contains(out, tok[len(tok)-10:]) || !strings.Contains(out, Redacted) {
				t.Errorf("%s: Text(%q) = %q", name, in, out)
			}
			if Leak(in) == "" || Leak(out) != "" {
				t.Errorf("%s: Leak before %q, after %q", name, Leak(in), Leak(out))
			}
		}
	}
	hook := "https://hooks.slack.com/services/T0AB1CD2E/B0AB1CD2E/" + fill(mixed, 24)
	if out := Text("curl " + hook); out != "curl https://hooks.slack.com/services/"+Redacted {
		t.Errorf("a Slack webhook: %q", out)
	}
}

// Text that looks like a token but is a name stays: the user needs it.
func TestTextTokenLookalikes(t *testing.T) {
	for _, in := range []string{
		"npm_config_cache=/home/runner/.npm",
		"npm_package_dependencies_react_dom_version",
		"npm_lifecycle_event",
		"the key AKIA is short, and AKIAEXAMPLE too",
		"arn:aws:iam::123456789012:role/runner AROAABC2DEF7ABC2DEF7",
		"SKIAKIAABC2DEF7ABC2DEF7",
		"AKIAABC2DEF7ABC2DEF7ABC2DEF7",
		"akiaabc2def7abc2def7",
		"xoxb-your-token-goes-here",
		"xoxo-hugs-and-kisses-to-the-team",
		"pk_live_aB3dE5fG7haB3dE5fG7h12",
		"task_live_view_of_the_runner_pool",
		"desk_test_environment_configuration",
		"sk_live_ is the prefix",
		"whsec_ is the prefix of a signing key",
		"AIzaShort",
		"AIza is the prefix of an API key",
		"ghp_ and github_pat_ are prefixes",
		"high_ghosts_",
		"https://ghcr.io/v2/jobvm/controller/blobs/sha256:79af51e87c8322518af49e38ffcd344e972a8abca5259eec1c951cd7459194e5",
		"commit bd43e8d0bd43e8d0bd43e8d0bd43e8d0bd43e8d0",
		"https://hooks.slack.com/services/ is the address",
		"gs://bucket/profiles/2026-12-22/jobvm-157276078778-a2/net.jsonl.gz",
		"glrt-short", "1//2 of the jobs", "file:///a//0/b",
	} {
		if out := Text(in); out != in {
			t.Errorf("Text(%q) = %q", in, out)
		}
		if l := Leak(in); l != "" {
			t.Errorf("Leak(%q) = %q", in, l)
		}
	}
}
