// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package scrub replaces values that look like secrets in text: GitHub
// and GitLab tokens, private keys, bearer tokens, JWTs, signed URL parts,
// passwords in URLs, long base64 blobs, and key=value pairs whose key names a
// secret. The diagnostic archive (jobvm logs --full) and the optimizer
// tool API (internal/optimize) use it.
package scrub

import "regexp"

type scrubRule struct {
	re   *regexp.Regexp
	repl string
}

// Redacted replaces a secret value.
const Redacted = "[REDACTED]"

const redacted = Redacted

var scrubRules = []scrubRule{
	{regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`), redacted},
	{regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})`), redacted},
	// GitLab tokens: runner (glrt-), personal, project and group access (glpat-).
	{regexp.MustCompile(`\bgl(rt|pat)-[A-Za-z0-9_.-]{16,}`), redacted},
	{regexp.MustCompile(`\bya29\.[0-9A-Za-z_\-.]+`), redacted},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), redacted},
	{regexp.MustCompile(`(?i)\b(bearer|basic|token)(\s+)[A-Za-z0-9._~+/=-]{8,}`), "${1}${2}" + redacted},
	{regexp.MustCompile(`(://)[^/\s:@"]+:[^/\s@"]+@`), "${1}" + redacted + "@"},
	{regexp.MustCompile(`(?i)([?&](?:x-goog-signature|x-goog-credential|x-amz-signature|x-amz-credential|x-amz-security-token|signature|sig|token|access_token|key)=)[^&\s"']+`), "${1}" + redacted},
	// key=value and "key": "value" pairs whose key names a secret.
	{regexp.MustCompile(`(?i)("?[a-z0-9_.-]*(?:secret|token|password|passwd|jit_?config|private_?key|api_?key|access_?key|credential)[a-z0-9_.-]*"?\s*[:=]\s*"?)([^\s",}&'\]]{4,})`), "${1}" + redacted},
	// Long base64 or hex blobs: a JIT config, a key, a token.
	{regexp.MustCompile(`[A-Za-z0-9+/_-]{160,}={0,2}`), redacted},
}

// Text replaces values that look like secrets.
func Text(s string) string {
	for _, r := range scrubRules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

// leakRules are the strong secret shapes. The archive writer refuses a
// file that still has one after Text.
var leakRules = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})`),
	regexp.MustCompile(`\bgl(rt|pat)-[A-Za-z0-9_.-]{16,}`),
	regexp.MustCompile(`\bya29\.[0-9A-Za-z_\-]{10,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
}

// Leak returns the first strong secret shape in s, or "".
func Leak(s string) string {
	for _, re := range leakRules {
		if re.MatchString(s) {
			return re.String()
		}
	}
	return ""
}
