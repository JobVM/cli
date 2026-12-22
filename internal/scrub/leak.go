// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package scrub

import (
	"encoding/base64"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// The last check of the diagnostic archive. It must find what Text misses.
// So it shares no rule, no pattern and no decoder with Text: keep it so. It
// makes the text flat, and then looks for the start of each token form
// anywhere, also in a word. A value counts only when it looks random: the
// text "ghp_ and github_pat_ are prefixes" is not a leak.

// shape is the start of a token and the least length of the rest.
type shape struct {
	name, prefix string
	min          int
	more         string // the characters of the rest that are not a letter or a digit
}

var shapes = func() []shape {
	var out []shape
	add := func(name string, min int, more string, prefixes ...string) {
		for _, p := range prefixes {
			out = append(out, shape{name, p, min, more})
		}
	}
	add("GitHub token", 20, "", "ghp_", "gho_", "ghu_", "ghs_", "ghr_")
	add("GitHub token", 20, "_", "github_pat_")
	add("GitLab token", 16, "_-.", "glpat-", "gloas-", "gldt-", "glrt-", "glrtr-", "glcbt-", "gljsrt-", "glptt-", "glft-",
		"glimt-", "glagent-", "glwt-", "glsoat-", "glffct-", "glhcat-", "GR1348941")
	add("Docker token", 20, "_-", "dckr_pat_", "dckr_oat_")
	add("Google token", 20, "_-.", "ya29.")
	add("Google token", 30, "_-", "1//0")
	add("Google key", 35, "_-", "AIza")
	add("Google client secret", 20, "_-", "GOCSPX-")
	add("Slack token", 18, "-", "xoxa-", "xoxb-", "xoxc-", "xoxe-", "xoxo-", "xoxp-", "xoxr-", "xoxs-", "xapp-")
	add("Slack token", 20, "%+/=_-", "xoxd-")
	add("Slack webhook", 20, "/_-", "hooks.slack.com/services/", "hooks.slack.com/workflows/", "hooks.slack.com/triggers/")
	add("Stripe key", 16, "", "sk_live_", "sk_test_", "rk_live_", "rk_test_")
	add("Stripe webhook secret", 24, "+/=", "whsec_")
	add("npm token", 36, "", "npm_")
	return out
}()

var (
	checkEscape = regexp.MustCompile(`\\+(?:u[0-9a-fA-F]{4}|x[0-9a-fA-F]{2}|[0-3][0-7][0-7]|[nrte0"'/\\])|%[0-9a-fA-F]{2}`)
	checkColor  = regexp.MustCompile(`(?:\x1b|\^\[|#033|\x{9b})?\[?[0-9;]+[mK]|(?:\x1b|\^\[|#033)(?:\[[mKJH]?|\(B)?|\x{9b}`)
	// A list of JSON is no class: ["VALUE"].
	checkClass = regexp.MustCompile(`\[[^\]\s]{0,60}?(?:a-z|A-Z|0-9|\\w|\\d)[^\]\s]{0,60}\]`)
	checkKey   = regexp.MustCompile(`-----BEGIN[A-Z0-9 +]*PRIVATE[ +]KEY`)
	checkJWT   = regexp.MustCompile(`eyJ[\w-]{8,}\.[\w-]{8,}\.[\w-]{8,}`)
	checkAWS   = regexp.MustCompile(`(?:^|[^A-Z0-9])A[KS]IA[A-Z2-7]{16}(?:[^A-Za-z0-9]|$)`)
	checkAuth  = regexp.MustCompile(`(?i)auth["']?\s*[:=]\s*["']?([a-z0-9+/_-]{12,})`)
)

// Leak returns the name of the first secret form that is still in s, or
// "". It never returns the value.
func Leak(s string) string {
	s = strings.ReplaceAll(s, Redacted, " ")
	flat := s
	for range 12 {
		next := checkEscape.ReplaceAllStringFunc(html.UnescapeString(flat), checkUnescape)
		if next == flat {
			break
		}
		flat = next
	}
	bare := strings.Map(checkVisible, checkColor.ReplaceAllString(flat, ""))
	// AWS keys have no sign that ends the prefix: look also at the text
	// with a space for each color.
	apart := strings.Map(func(r rune) rune {
		if checkVisible(r) < 0 {
			return ' '
		}
		return r
	}, checkColor.ReplaceAllString(flat, " "))
	// A rule of a secret scanner (glpat-[A-Za-z0-9_-]{20}) is no token.
	joined := strings.Map(checkPlain, checkClass.ReplaceAllString(bare, " "))
	last := ""
	for _, t := range []string{s, flat, bare, apart, joined} {
		if t == last {
			continue
		}
		last = t
		if name := leakIn(t); name != "" {
			return name
		}
	}
	return ""
}

// checkVisible returns r, or -1 for a character that nobody sees.
func checkVisible(r rune) rune {
	if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0x7f || unicode.Is(unicode.Cf, r) {
		return -1
	}
	return r
}

// checkPlain returns r when a token or the text around it can have it, or -1.
func checkPlain(r rune) rune {
	if r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || strings.ContainsRune("_./+=%- \t\r\n", r) {
		return r
	}
	return -1
}

func checkUnescape(e string) string {
	if e[0] == '%' {
		n, _ := strconv.ParseUint(e[1:], 16, 8)
		return string(rune(n))
	}
	e = strings.TrimLeft(e, `\`)
	if e == "" {
		return `\`
	}
	base, digits := 16, e[1:]
	switch e[0] {
	case 'n', 'r', 't':
		return "\n"
	case 'e':
		return "\x1b"
	case '"', '\'', '/':
		return e
	case '0', '1', '2', '3':
		base, digits = 8, e
	}
	n, _ := strconv.ParseUint(digits, base, 32)
	return string(rune(n))
}

func leakIn(s string) string {
	for _, sh := range shapes {
		for rest := s; ; {
			i := strings.Index(rest, sh.prefix)
			if i < 0 {
				break
			}
			rest = rest[i+len(sh.prefix):]
			if looksRandom(rest, sh) {
				return sh.name
			}
		}
	}
	switch {
	case strings.Contains(s, "PRIVATE") && checkKey.MatchString(s):
		return "private key"
	case strings.Contains(s, "eyJ") && checkJWT.MatchString(s):
		return "JWT"
	case (strings.Contains(s, "AKIA") || strings.Contains(s, "ASIA")) && checkAWS.MatchString(s):
		return "AWS key"
	}
	for _, m := range checkAuth.FindAllStringSubmatch(s, -1) {
		v := strings.NewReplacer("-", "+", "_", "/").Replace(m[1])
		b, _ := base64.RawStdEncoding.DecodeString(v[:len(v)/4*4])
		for i, c := range b {
			if c < 0x20 || c > 0x7e {
				break
			}
			if c == ':' && i < len(b)-3 {
				return "registry password"
			}
		}
	}
	return ""
}

// looksRandom tells if the value at the start of s is long enough and has
// letters and digits, or letters of both cases.
func looksRandom(s string, sh shape) bool {
	n, digit, upper, lower := 0, false, false, false
	for ; n < len(s) && n < 256; n++ {
		c := s[n]
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= 'a' && c <= 'z':
			lower = true
		default:
			if strings.IndexByte(sh.more, c) < 0 {
				return n >= sh.min && (digit && (upper || lower) || upper && lower)
			}
		}
	}
	return n >= sh.min && (digit && (upper || lower) || upper && lower)
}
