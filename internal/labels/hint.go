// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

// The help text of a label error: the nearest valid name, the separator
// that the label needs, and the address of the label page.
//
// The text is a part of the error, so the job log, jobvm logs, the console,
// the events, the controller log and the GitLab setup all show the same
// text. A label is text of a stranger: quoted makes it short and escapes it.

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
)

// quotedMax is the length limit of a label text in an error, in bytes and
// after the escapes. It keeps the end of the error (the help) in the
// limits of the event (300 bytes) and of the job log (500 bytes).
const quotedMax = 48

// quoted returns s in quotes for an error: ASCII only, control characters
// and escape codes as \x1b, and at most about quotedMax bytes. A letter of
// another alphabet that looks like a Latin one shows as \u0441.
func quoted(s string) string {
	q := strconv.QuoteToASCII(s)
	if len(q) <= quotedMax {
		return q
	}
	end := 0
	for i := range s {
		if len(strconv.QuoteToASCII(s[:i])) > quotedMax-3 {
			break
		}
		end = i
	}
	return strconv.QuoteToASCII(s[:end] + "...")
}

// PageURL is the public page of the label keys.
var PageURL = docsurl.URL("docs/labels.md")

// withHelp adds the help and the page address to a label error.
func withHelp(err error, help, anchor string) error {
	switch {
	case help == "":
		return fmt.Errorf("%w. See %s#%s", err, PageURL, anchor)
	case strings.HasSuffix(help, "?"):
		return fmt.Errorf("%w; %s See %s#%s", err, help, PageURL, anchor)
	}
	return fmt.Errorf("%w; %s. See %s#%s", err, help, PageURL, anchor)
}

func didYouMean(s string) string {
	if s == "sticky-save="+StickySaveAlways { // not valid without a sticky disk (Validate)
		return "did you mean " + quoted(s) + " together with sticky=NAME?"
	}
	return "did you mean " + quoted(s) + "?"
}

// knownKeys are the keys of Spec.apply. TestKnownKeys compares them with
// the code.
var knownKeys = []string{
	"cpu", "ram", "mem", "memory", "family", "families", "type", "machine", "machine-type", "arch", "os", "runtime",
	"disk", "disk-type", "spot", "fallback", "image", "zone", "isolation", "max-hours", "ssh", "smt", "debug",
	"extras", "tmpfs", "local-ssd", "nested-virt", "gpu", "sticky", "sticky-save", "retry", "region", "env",
	"private", "optimize", "max-start", "max-cost", "expected", "expected-time", "worker-pool", "worker-pools",
	"runner", "fleet",
}

// otherNames are usual names of a key that are not near its spelling, and
// "" for a name that is near a key with another meaning.
var otherNames = map[string]string{
	"core": "cpu", "cores": "cpu", "vcpus": "cpu",
	"storage": "disk", "instance": "type", "instance-type": "type",
	"arm": "arch", "time": "", "timeout": "",
}

// simpleExtras are the extras= names of Extras.parse without the parts of
// the job profile and the build tools.
var simpleExtras = []string{
	"tmpfs", "local-ssd", "nested-virt", "docker-cache", "ebpf", "no-ebpf", "no-telemetry", "otel", "no-build-cache",
	"go-cache", "ccache", "no-git-cache", "no-action-cache", "no-tar-wrapper", "no-zstd-wrapper",
	"container-tar-wrapper", "thp-madvise", "docker-nosync", "cache", "no-cache", "unsafe-io", "no-unsafe-io", "obi",
	"no-obi", "no-summary", "summary-private", "profiling", "no-profiling",
}

func knownExtras() []string {
	out := slices.Clone(simpleExtras)
	for _, p := range ProfileParts {
		if p != "gpu" { // extras=gpu is an error with its own text
			out = append(out, p)
		}
		out = append(out, "no-"+p)
	}
	for _, t := range BuildSwitches {
		out = append(out, "build-"+t, "no-build-"+t)
	}
	return out
}

// choices are the words of a key whose value is one of some words. gpu and
// arch are not here: a near name there is other hardware.
var choices = map[string][]string{
	"os":          {"linux", "windows"},
	"runtime":     {"vm", RuntimeServerless},
	"spot":        append([]string{"true", "false"}, Strategies...),
	"disk":        DiskClasses,
	"isolation":   {"standard", "strict"},
	"retry":       {RetryWhenInterrupted, RetryFalse},
	"optimize":    append([]string{OptimizeOff}, Goals...),
	"sticky-save": {StickySaveSuccess, StickySaveAlways},
	"fallback":    {"true", "false"}, "ssh": {"true", "false"}, "private": {"true", "false"}, "debug": {"true", "false"},
	"tmpfs": {"true", "false"}, "local-ssd": {"true", "false"}, "nested-virt": {"true", "false"},
}

// units are the units that a user writes after a number of a key.
var units = map[string]*regexp.Regexp{
	"cpu":       regexp.MustCompile(`^(\d+)-?(c|v?cpus?|cores?)$`),
	"ram":       regexp.MustCompile(`^(\d+)-?(g|gb|gib|ram)$`),
	"disk":      regexp.MustCompile(`^(\d+)-?(g|gb|gib)$`),
	"max-hours": regexp.MustCompile(`^(\d+)-?(h|hours?)$`),
}

// valid tells if JobVM takes the part k=v.
func valid(k, v string) bool {
	s := Defaults()
	return s.apply(k, v) == nil
}

// setError adds the help to the error of the part k=v.
func setError(k, v string, err error) error {
	if errors.Is(err, errUnknownKey) {
		return withHelp(err, keyHelp(k, v), "label-keys")
	}
	anchor := "label-keys"
	var xe unknownExtra
	if errors.As(err, &xe) {
		anchor = "extras-values"
	}
	if h := separatorHelp(k, v); h != "" {
		return withHelp(err, h, anchor)
	}
	if xe != "" {
		return withHelp(err, extraHelp(string(xe)), anchor)
	}
	ck := k
	if k == "mem" || k == "memory" {
		ck = "ram"
	}
	lv := strings.ToLower(v)
	if re := units[ck]; re != nil {
		if m := re.FindStringSubmatch(lv); m != nil && valid(k, m[1]) {
			return withHelp(err, didYouMean(k+"="+m[1]), anchor)
		}
	}
	if n := nearest(lv, choices[k]); n != "" {
		return withHelp(err, didYouMean(k+"="+n), anchor)
	}
	return withHelp(err, "", anchor)
}

// keyHelp is the help for the unknown key k.
func keyHelp(k, v string) string {
	if all := knownExtras(); slices.Contains(all, k) {
		// unsafe-io=false must not suggest the opposite, extras=unsafe-io.
		if on, err := parseBool(k, v); err == nil && !on {
			if k = "no-" + k; !slices.Contains(all, k) {
				return ""
			}
		}
		return didYouMean("extras=" + k)
	}
	n, ok := otherNames[k]
	if !ok {
		n = nearest(k, knownKeys)
	}
	switch {
	case n == "":
		return separatorHelp("", v)
	case v != "" && len(v) <= 20 && valid(n, v):
		return didYouMean(n + "=" + v)
	}
	return didYouMean(n)
}

// extraHelp is the help for the unknown extra x: the nearest name, or at
// most 3 names that start with it.
func extraHelp(x string) string {
	all := knownExtras()
	if n := nearest(x, all); n != "" {
		return didYouMean(n)
	}
	var out []string
	for _, n := range all {
		if len(x) >= minNear && strings.HasPrefix(n, x+"-") && len(out) < 3 {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return "did you mean " + strings.Join(out, " or ") + "?"
}

// separatorHelp is the help for a value that has more than one part or
// more than one name with the wrong character between them.
func separatorHelp(k, v string) string {
	i := strings.IndexAny(v, ",; ")
	if i < 0 {
		return ""
	}
	name := map[byte]string{',': "a comma", ';': "a semicolon", ' ': "a space"}[v[i]]
	switch {
	case strings.Contains(v[i:], "="):
		return `put "/" between the parts, not ` + name
	case k == "family" || k == "families" || k == "extras" || k == "worker-pool" || k == "worker-pools":
		return `put "+" between the names, not ` + name
	}
	return ""
}

var (
	sizePart    = regexp.MustCompile(`^(cpu|ram)[:_-]?(\d+)$`)
	machinePart = regexp.MustCompile(`^[a-z][a-z0-9]{1,4}-(standard|highmem|highcpu)-\d+$`)
	bareParts   = map[string]string{
		"x64": "arch=x64", "amd64": "arch=x64", "arm64": "arch=arm64", "linux": "os=linux", "windows": "os=windows",
		"spot": "spot=true", "ssh": "ssh=true", "private": "private=true", "serverless": "runtime=serverless",
	}
)

// NoValueError is the error of a label part that has no "=".
func NoValueError(part string) error {
	err := fmt.Errorf("labels: part %s has no '='", quoted(part))
	return withHelp(err, partHelp(strings.ToLower(strings.TrimSpace(part))), "label-keys")
}

func partHelp(p string) string {
	if v := bareParts[p]; v != "" {
		return didYouMean(v)
	}
	if slices.Contains(knownExtras(), p) {
		return didYouMean("extras=" + p)
	}
	// "4cpu", "16ram", "cpu4", "cpu-4", "cpu:4". "16gb" can be ram or disk.
	k, v := "", ""
	if m := sizePart.FindStringSubmatch(p); m != nil {
		k, v = m[1], m[2]
	} else if m := units["cpu"].FindStringSubmatch(p); m != nil {
		k, v = "cpu", m[1]
	} else if m := units["ram"].FindStringSubmatch(p); m != nil && m[2] == "ram" {
		k, v = "ram", m[1]
	} else if machinePart.MatchString(p) {
		k, v = "type", p
	}
	if k != "" && valid(k, v) {
		return didYouMean(k + "=" + v)
	}
	if k, _, ok := strings.Cut(p, ":"); ok && slices.Contains(knownKeys, k) {
		return `write key=value, not key:value`
	}
	return "write key=value, for example cpu=4"
}

// minNear is the shortest text that gets a suggestion from the spelling.
const minNear = 3

// Nearest returns the one name that is near s, or "". The CLI uses it for a
// command that it does not know.
func Nearest(s string, names []string) string { return nearest(s, names) }

// nearest returns the one name that is near s, or "". Near is: the same
// letters without "-" and "_", or 1 edit (2 edits for 6 letters or more).
// With two names at the same distance, there is no answer: no guess.
func nearest(s string, names []string) string {
	if len(s) < minNear || len(s) > 40 {
		return ""
	}
	plain := strings.NewReplacer("-", "", "_", "")
	for _, n := range names {
		if plain.Replace(n) == plain.Replace(s) {
			return n
		}
	}
	best, bestD, tie := "", 2, false
	if len(s) >= 6 {
		bestD = 3
	}
	for _, n := range names {
		if len(n) < minNear {
			continue
		}
		switch d := distance(s, n); {
		case d < bestD:
			best, bestD, tie = n, d, false
		case d == bestD && best != "":
			tie = true
		}
	}
	if tie {
		return ""
	}
	return best
}

// distance is the count of the edits from a to b: a letter more, less or
// other, or two letters in the wrong order.
func distance(a, b string) int {
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}

// errUnknownKey marks the error of a key that JobVM does not know.
var errUnknownKey = errors.New("labels: unknown key")

type unknownKeyError string

func (e unknownKeyError) Error() string        { return errUnknownKey.Error() + " " + quoted(string(e)) }
func (e unknownKeyError) Is(target error) bool { return target == errUnknownKey }

// unknownExtra is the error of an extras= name that JobVM does not know.
type unknownExtra string

func (e unknownExtra) Error() string { return "labels: unknown extra " + quoted(string(e)) }
