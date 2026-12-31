// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package scrub replaces values that look like secrets in text: tokens
// with a known prefix (GitHub, GitLab, Google, AWS, Slack, Stripe, npm and
// Docker Hub), registry logins, private keys, bearer tokens, JWTs, signed URL parts, passwords in
// URLs, long base64 blobs, and key=value pairs whose key names a secret.
// The diagnostic archive (jobvm logs --full) and the optimizer tool API
// (internal/optimize) use it.
package scrub

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type scrubRule struct {
	re *regexp.Regexp
	// hints are texts in lower case. The first line of each match has one
	// of them, so the rule reads only the lines near a hint (hint.go).
	hints []string
	// more is the number of lines after the first one that a match can use.
	more int
	// secret are the groups that can hold the secret. Text replaces the
	// first one that matched. The other text of the match stays.
	secret []int
	// keep, when set, gets the submatch indexes of a match. It returns
	// true when the match is not a secret and stays as it is.
	keep func(s string, m []int) bool
}

// pairHints are the hints of secretWord.
var pairHints = []string{"secret", "token", "passw", "passphrase", "jit", "private", "key", "credential"}

// Redacted replaces a secret value.
const Redacted = "[REDACTED]"

const redacted = Redacted

// secretWord is a word of a key that names a secret. A key in an HTTP
// header has "-" (X-Api-Key).
const secretWord = `(?:secret|token|password|passwd|passphrase|jit_?config|private[_-]?key|api[_-]?key|access[_-]?key|account[_-]?key|credential)`

// secretPair is a key that names a secret, the sign after it (":", "=" or
// "=>") and the value. The key can have quotes, also escaped ones (JSON in
// a string). A value in quotes goes up to the closing quote, also with
// spaces: "VALUE", 'VALUE' and \"VALUE\". In a shell, '\” and '"'"' are a
// quote inside of a value in single quotes. Three quotes open a text in
// Python, and "|" or ">" opens a text in YAML: its first line goes. The
// groups are: 1 the key and the sign, then the opening quote and the value
// of each form.
const secretPair = `(?i)(\\*["']?[a-z0-9_.-]*` + secretWord + `[a-z0-9_.-]*\\*["']?\s*(?::=|[:=]>?)\s*(?:!!str\s+)?(?:[|>][+-]?[ \t]*\r?\n\s*)?)(?:` +
	`("(?:"")?)((?:[^"\\\r\n]|\\[^\r\n]){4,})|` +
	`('(?:'')?)((?:[^'\r\n]|'\\''|'"'"'){4,})|` +
	`(\\+")((?:[^"\\\r\n]|\\\\\\"|\\\\|\\[^"\\\r\n]){4,})|` +
	`(\\+'|'\\'')((?:[^'\\\r\n]|\\[^'\r\n]){4,})|` +
	`(\\*["']?)([^\s",}&'\]]{4,}))`

// tokenRule finds a token with a clear prefix and length. A form that is
// also a normal name must not be here: pk_live_ (a public Stripe key),
// AROA (the ID of an AWS role), npm_config_cache.
//
// Group 1 is a token anywhere, also directly after a letter: the prefix is
// no part of a word, or the token has its full length. Group 2 is a
// shorter token after a character that is not a letter or a digit. Group 3
// is an AWS key: the ID of an access key or of a session key.
var tokenRule = regexp.MustCompile(`(` + strings.Join([]string{
	// GitHub. An installation token can hold a JWT: ghs_APPID_JWT.
	`gh[pousr]_[A-Za-z0-9]{36,}`, `github_pat_[A-Za-z0-9_]{16,}`,
	// GitLab, https://docs.gitlab.com/security/tokens/#token-prefixes.
	// GR1348941 is the start of an old runner registration token.
	`gl(?:pat|oas|dt|rtr?|cbt|jsrt|ptt|ft|imt|agent|wt|soat|ffct|hcat)-[A-Za-z0-9_.-]{16,}`, `GR1348941[A-Za-z0-9_-]{16,}`,
	// Google: an access token, an API key, an OAuth client secret and a
	// refresh token.
	`ya29\.[0-9A-Za-z_\-.]{20,}`, `AIza[0-9A-Za-z_-]{35,}`, `GOCSPX-[0-9A-Za-z_-]{20,}`, `1//0[0-9A-Za-z_-]{30,}`,
	// Slack: a digit comes after the prefix, but not in a cookie (xoxd).
	`xox[abceoprs](?:\.xox[a-z])?-[0-9][A-Za-z0-9-]{15,}`, `xoxd-[A-Za-z0-9%+/=_-]{20,}`, `xapp-[0-9]-[A-Za-z0-9-]{20,}`,
	// Stripe: a secret key, a restricted key and a webhook secret.
	`[sr]k_(?:live|test)_[A-Za-z0-9]{24,}`, `whsec_[A-Za-z0-9+/=]{24,}`,
	// npm and Docker Hub.
	`npm_[A-Za-z0-9]{36,}`, `dckr_[po]at_[A-Za-z0-9_-]{16,}`,
	// A JWT.
	`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`,
}, "|") + `)|(?:^|[^A-Za-z0-9])(` +
	`gh[pousr]_[A-Za-z0-9_.-]{16,}|ya29\.[0-9A-Za-z_\-.]+|[sr]k_(?:live|test)_[A-Za-z0-9]{16,}` +
	`)|(?:^|[^A-Z0-9])((?:AKIA|ASIA)[A-Z2-7]{16})`)

var authKey = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])auth$`)

var scrubRules = []scrubRule{
	{re: tokenRule, secret: []int{1, 2, 3}, hints: tokenHints, keep: func(s string, m []int) bool {
		// Keep group 3 (AKIA/ASIA) only when followed by an ASCII alphanumeric
		// character, without consuming trailing delimiters like '\n' or '_'.
		if len(m) >= 8 && m[6] >= 0 && m[7] < len(s) {
			c := s[m[7]]
			return ('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z') || ('0' <= c && c <= '9')
		}
		return false
	}},
	// The URL of a Slack webhook: its path is the secret.
	{re: regexp.MustCompile(`hooks\.slack\.com/(?:services|workflows|triggers)/([A-Za-z0-9/_-]{20,})`), secret: []int{1}, hints: []string{"hooks.slack.com/"}},
	// "Bearer VALUE", "Basic VALUE", "token VALUE". A word of
	// plainAfterToken stays, for example "a token credential". In a URL,
	// "+" is a space.
	{re: regexp.MustCompile(`(?i)\b(?:bearer|basic|token)[\s+]+([A-Za-z0-9._~+/=-]{8,})`), secret: []int{1}, hints: []string{"bearer", "basic", "token"}, more: 1,
		keep: func(s string, m []int) bool {
			return plainAfterToken[plainWord(s[m[2]:m[3]])] || timeStamp.MatchString(s[m[2]:m[3]])
		}},
	{re: regexp.MustCompile(`://([^/\s:@"]*:[^/\s"]+)@`), secret: []int{1}, hints: []string{"://"}},
	{re: regexp.MustCompile(`(?i)[?&](?:x-goog-signature|x-goog-credential|x-amz-signature|x-amz-credential|x-amz-security-token|signature|sig|token|access_token|key)=([^&\s"']+)`), secret: []int{1}, hints: []string{"signature=", "credential=", "sig=", "token=", "key="}},
	{re: regexp.MustCompile(`(?i)_gitlab_session[a-z0-9_]*=([^;\s"',]{8,})`), secret: []int{1}, hints: []string{"_gitlab_session"}},
	// The login of a registry: "auth" in the Docker config, _auth in
	// .npmrc. "auth" is also a normal word: authValue looks at the value.
	{re: regexp.MustCompile(`(?i)(?:^|[^a-z0-9])auth\\*["']?\s*[:=]\s*\\*["']?([a-z0-9+/_-]{8,}={0,2})`), secret: []int{1}, hints: []string{"auth"}, more: 2,
		keep: func(s string, m []int) bool { return !authValue(s[m[2]:m[3]]) }},
	// key=value and "key": "value" pairs whose key names a secret.
	{re: regexp.MustCompile(secretPair), secret: []int{3, 5, 7, 9, 11}, hints: pairHints, more: 4, keep: keepPair},
	// An option of a command and its value: --password VALUE. The value can
	// be the name of a file or of a secret: docker build --secret id=NAME.
	{re: regexp.MustCompile(`(?i)(?:^|[\s"'])--?(?:[a-z0-9]+[_-])*` + secretWord + `["']?,?\s+(?:["']?)([^\s"',]{4,})`), secret: []int{1}, hints: pairHints, more: 1,
		keep: func(s string, m []int) bool {
			return plainOption.MatchString(s[m[2]:m[3]]) || timeStamp.MatchString(s[m[2]:m[3]])
		}},
}

// timeStamp is the start of the next line in a log of GitHub. It is no value
// of the word at the end of the line before.
var timeStamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d(?::\d\d:\d\d(?:\.\d+)?Z?)?$`)

// plainOption is no secret after an option: the next option, a variable, a
// redirect, or the name of a build secret.
var plainOption = regexp.MustCompile(`^(?:[-$<>|&(\\]|(?:id|type|src|source|env)=)`)

// authValue tells if the value of the key "auth" is a login: base64 of
// USER:PASSWORD, or a long value that is not a word.
func authValue(v string) bool {
	d := unbase64(v)
	// After the login, the text of the log can go on without a sign.
	if i := strings.IndexFunc(d, func(r rune) bool { return r < 0x20 || r > 0x7e }); i >= 0 {
		d = d[:i]
	}
	if len(d) >= 6 && strings.Contains(d, ":") {
		return true
	}
	return len(v) >= 20 && strings.ContainsAny(v, "0123456789") && strings.ToLower(v) != v
}

// expression is the name of a workflow secret, not its value.
var expression = regexp.MustCompile(`^\$\{\{ *secrets\.[A-Za-z0-9_]+ *\}\}$`)

// keepPair tells if the value of a secretPair match stays. A plain
// "token: value" or "credential: value" without quotes is also prose ("a
// token credential: gh.auth checks"): there a word of plainAfterColon
// stays.
func keepPair(s string, m []int) bool {
	for _, g := range []int{3, 5, 7} {
		if m[2*g] >= 0 {
			return expression.MatchString(s[m[2*g]:m[2*g+1]])
		}
	}
	if m[2*11] < 0 {
		return false
	}
	v := s[m[2*11]:m[2*11+1]]
	return v == strings.TrimSuffix(redacted, "]") || // the value is already removed
		timeStamp.MatchString(v) ||
		plainKey.MatchString(s[m[2]:m[2*11]]) && plainAfterColon[plainWord(v)]
}

// span is a part of the text that goes.
type span struct{ from, to int }

// Text replaces values that look like secrets. It runs each rule on the
// text and on its decoded views, and removes each part that one of them
// finds. The rest of the text does not change.
func Text(s string) string {
	spans := secrets(s, nil)
	for _, v := range views(s) {
		for _, sp := range secrets(string(v.b), nil) {
			spans = append(spans, span{v.from[sp.from], v.to[sp.to-1]})
		}
	}
	if len(spans) == 0 {
		return s
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].from < spans[j].from })
	var b strings.Builder
	last := 0
	for i := 0; i < len(spans); {
		sp := spans[i]
		for i++; i < len(spans) && spans[i].from <= sp.to; i++ {
			sp.to = max(sp.to, spans[i].to)
		}
		b.WriteString(s[last:sp.from])
		b.WriteString(redacted)
		last = sp.to
	}
	b.WriteString(s[last:])
	return b.String()
}

// secrets appends the parts of s that a rule finds.
func secrets(s string, out []span) []span {
	out = append(append(out, keys(s)...), blobs(s)...)
	h := newHinted(s)
	out = append(out, h.lists()...)
	for _, r := range scrubRules {
		for _, part := range h.parts(r.hints, r.more) {
			for _, m := range r.re.FindAllStringSubmatchIndex(s[part.from:part.to], -1) {
				if r.keep != nil && r.keep(s[part.from:part.to], m) {
					continue
				}
				for _, g := range r.secret {
					if m[2*g] >= 0 {
						out = append(out, span{part.from + m[2*g], part.from + m[2*g+1]})
						break
					}
				}
			}
		}
	}
	return out
}

// The lines before and after a private key. PGP has "BLOCK" in it, and SSH2
// has four signs and a space.
var (
	keyBegin = regexp.MustCompile(`-{4,5} ?BEGIN[ +][A-Z0-9 +]*PRIVATE[ +]KEY(?:[ +]BLOCK)?[ +]?-{4,5}`)
	keyEnd   = regexp.MustCompile(`-{4,5} ?END[ +][A-Z0-9 +]*PRIVATE[ +]KEY(?:[ +]BLOCK)?[ +]?-{4,5}`)
)

// MaxKeyLines is the largest number of lines of a key with no end line. A
// log can also have only the text of the begin line, for example in the
// output of a scanner. Then the lines after this limit stay.
const MaxKeyLines = 250

// keys returns the private keys of s.
func keys(s string) []span {
	if !strings.Contains(s, "BEGIN") || !strings.Contains(s, "PRIVATE") {
		return nil
	}
	begins, ends := keyBegin.FindAllStringIndex(s, -1), keyEnd.FindAllStringIndex(s, -1)
	var out []span
	for i, b := range begins {
		next := len(s)
		if i+1 < len(begins) {
			next = begins[i+1][0]
		}
		for len(ends) > 0 && ends[0][0] < b[1] {
			ends = ends[1:]
		}
		if len(ends) > 0 && ends[0][0] < next {
			out = append(out, span{b[0], ends[0][1]})
			continue
		}
		to := b[1]
		for n := 0; n < MaxKeyLines && to < next; n++ {
			if j := strings.IndexByte(s[to:next], '\n'); j >= 0 {
				to += j + 1
			} else {
				to = next
			}
		}
		out = append(out, span{b[0], to})
	}
	return out
}

// OpenKey tells if a private key starts in s and does not end there. With
// open, a key started before s. A log can have one entry for each line of
// a key: the lines in the middle have no sign of a key.
func OpenKey(s string, open bool) bool {
	if v := views(s); len(v) > 0 {
		s = string(v[0].b)
	}
	begin, end := keyBegin.FindAllStringIndex(s, -1), keyEnd.FindAllStringIndex(s, -1)
	if len(begin) == 0 {
		return open && len(end) == 0
	}
	return len(end) == 0 || begin[len(begin)-1][0] > end[len(end)-1][0]
}

// The words that the scrub keeps. The lists are closed on purpose: a
// rule about the look of a value (its length, a digit) also keeps a weak
// password or a short token. Add only a word of a real product text. A
// word that is not in the lists is removed, also when it is prose.
var (
	// plainAfterToken: words after "Bearer", "Basic" or "token". The rule
	// starts at 8 characters.
	plainAfterToken = words("authentication authorization challenge credential credentials endpoint " +
		"exchange exchanges rejected replaced rotation variable verification")
	// plainAfterColon: words after "token:" or "credential:".
	plainAfterColon = words("gh.auth open scopes")
	// plainKey is a key that is also a word of a sentence. A key such as
	// "password: " or "gh_token: " is not one.
	plainKey = regexp.MustCompile(`(?i)^(token|credential): $`)
)

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// plainWord returns v in lower case, with no punctuation at its end.
func plainWord(v string) string { return strings.ToLower(strings.TrimRight(v, ".,;:")) }

// JSON replaces values that look like secrets in each string of a JSON
// document. It does not scrub the encoded text: a rule can then remove
// the backslash of an escape, and the JSON becomes invalid. A string or
// a number of 4 characters or more under a key that names a secret
// becomes Redacted, also in a list. A key is also scrubbed, because it can hold a token.
// The output is compact JSON with the keys in the same order.
func JSON(raw []byte) ([]byte, error) {
	// Unmarshal checks the full text first, also its depth.
	var all json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var b bytes.Buffer
	if err := jsonValue(&b, dec, ""); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// secretKey matches an object key that names a secret, as the key=value
// rule of scrubRules does in text.
var secretKey = regexp.MustCompile(`(?i)` + secretWord)

// jsonValue writes the next value of dec. key is its key in an object.
func jsonValue(b *bytes.Buffer, dec *json.Decoder, key string) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	switch x := t.(type) {
	case json.Delim:
		b.WriteString(x.String())
		for n := 0; dec.More(); n++ {
			if n > 0 {
				b.WriteByte(',')
			}
			k := key // a list under a key that names a secret
			if x == '{' {
				t, err := dec.Token()
				if err != nil {
					return err
				}
				k, _ = t.(string)
				writeString(b, Text(k))
				b.WriteByte(':')
			}
			if err := jsonValue(b, dec, k); err != nil {
				return err
			}
		}
		if t, err = dec.Token(); err != nil {
			return err
		}
		b.WriteString(t.(json.Delim).String())
	case string:
		if len(x) >= 4 && secretKey.MatchString(key) || authKey.MatchString(key) && authValue(x) {
			x = redacted
		}
		writeString(b, Text(x))
	case json.Number:
		if len(x) >= 4 && secretKey.MatchString(key) {
			writeString(b, redacted)
		} else {
			b.WriteString(x.String())
		}
	case bool:
		b.WriteString(strconv.FormatBool(x))
	default:
		b.WriteString("null")
	}
	return nil
}

func writeString(b *bytes.Buffer, s string) {
	enc := json.NewEncoder(b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string has no error
	b.Truncate(b.Len() - 1)
}
