// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// HostKind is the type of GitHub that an install uses.
type HostKind string

// The host kinds (docs/ghes.md).
const (
	// Dotcom is github.com (also GitHub Enterprise Cloud without data
	// residency).
	Dotcom HostKind = "github.com"
	// GHES is GitHub Enterprise Server: one host name of the customer.
	GHES HostKind = "ghes"
	// GHECom is GitHub Enterprise Cloud with data residency:
	// SUBDOMAIN.ghe.com.
	GHECom HostKind = "ghe.com"
)

// DefaultHost is the host name of github.com.
const DefaultHost = "github.com"

// Host is the GitHub that an install uses (the setting github_host,
// JOBVM_GITHUB_HOST). The zero value is github.com.
//
// The URLs (docs/ghes.md, "Sources"):
//
//   - github.com: web https://github.com, REST API https://api.github.com.
//   - GHES: web https://HOST, REST API https://HOST/api/v3, GraphQL
//     https://HOST/api/graphql.
//   - GHE.com: web https://SUBDOMAIN.ghe.com, REST and GraphQL API
//     https://api.SUBDOMAIN.ghe.com.
type Host struct {
	name   string // lower case host name, with a port when not 443; "" is github.com
	scheme string // "https"; "http" only for a test server
}

// ParseHost reads a github_host value. It accepts a host name
// ("github.com", "ghe.example.com", "octocorp.ghe.com"), an optional
// port, and an optional "https://" prefix. "http://" is accepted only for
// a loopback address (a test server). An empty value is github.com.
func ParseHost(s string) (Host, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Host{}, nil
	}
	scheme := "https"
	if rest, ok := strings.CutPrefix(s, "https://"); ok {
		s = rest
	} else if rest, ok := strings.CutPrefix(s, "http://"); ok {
		s, scheme = rest, "http"
	}
	s = strings.TrimRight(s, "/")
	if s == "" || strings.ContainsAny(s, "/?#@%") || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
		return Host{}, fmt.Errorf("github_host %q: want a host name such as ghe.example.com, without a path", s)
	}
	u, err := url.Parse(scheme + "://" + s)
	if err != nil || u.Hostname() == "" {
		return Host{}, fmt.Errorf("github_host %q: not a host name", s)
	}
	name := strings.ToLower(u.Hostname())
	bare := name
	if strings.Contains(name, ":") {
		name = "[" + name + "]" // an IPv6 literal keeps its brackets in a URL
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return Host{}, fmt.Errorf("github_host %q: bad port", s)
		}
		if !(scheme == "https" && n == 443) {
			name = net.JoinHostPort(bare, p)
		}
	}
	if scheme == "http" {
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return Host{}, fmt.Errorf("github_host %q: http:// is only for a loopback test server; use https", s)
		}
	}
	switch name {
	case "github.com", "www.github.com":
		return Host{}, nil
	case "api.github.com":
		return Host{}, fmt.Errorf("github_host %q: give the web host github.com, not the API host", s)
	}
	if strings.HasPrefix(name, "api.") && strings.HasSuffix(name, ".ghe.com") {
		return Host{}, fmt.Errorf("github_host %q: give the web host %s, not the API host", s, strings.TrimPrefix(name, "api."))
	}
	h := Host{name: name, scheme: scheme}
	if strings.HasSuffix(name, ".ghe.com") && h.Kind() != GHECom {
		return Host{}, fmt.Errorf("github_host %q: a GHE.com host is SUBDOMAIN.ghe.com", s)
	}
	return h, nil
}

// MustHost is ParseHost for a constant value. It panics on an error.
func MustHost(s string) Host {
	h, err := ParseHost(s)
	if err != nil {
		panic(err)
	}
	return h
}

// Name returns the host name (with a port when it is not 443), for
// example "github.com" or "ghe.example.com".
func (h Host) Name() string {
	if h.name == "" {
		return DefaultHost
	}
	return h.name
}

// String returns Name.
func (h Host) String() string { return h.Name() }

// Kind returns the host kind.
func (h Host) Kind() HostKind {
	if h.name == "" {
		return Dotcom
	}
	if sub, ok := strings.CutSuffix(h.name, ".ghe.com"); ok && sub != "" && !strings.ContainsAny(sub, ".:") {
		return GHECom
	}
	return GHES
}

// IsDotcom tells if the host is github.com.
func (h Host) IsDotcom() bool { return h.name == "" }

func (h Host) sch() string {
	if h.scheme == "" {
		return "https"
	}
	return h.scheme
}

// Web returns the web base URL, without a trailing slash: the links to
// GitHub pages (App settings, installations) and the App manifest flow.
func (h Host) Web() string {
	if h.name == "" {
		return "https://github.com"
	}
	return h.sch() + "://" + h.name
}

// API returns the REST API base URL, without a trailing slash.
func (h Host) API() string {
	switch h.Kind() {
	case Dotcom:
		return "https://api.github.com"
	case GHECom:
		return h.sch() + "://api." + h.name
	}
	return h.sch() + "://" + h.name + "/api/v3"
}

// EgressHosts returns the allow-list entries (agent egress proxy) that
// the runner needs in addition to the github.com list: the host and its
// subdomains. GHES with subdomain isolation serves parts of the instance
// on subdomains of the host. GitHub lists *.SUBDOMAIN.ghe.com for
// GHE.com. github.com returns nil: the agent has its list already.
func (h Host) EgressHosts() []string {
	if h.name == "" {
		return nil
	}
	n := h.name
	if host, _, err := net.SplitHostPort(n); err == nil {
		n = host
	}
	return []string{n, "*." + n}
}

// Version is a GHES release version: MAJOR.MINOR (the patch level does
// not change the API).
type Version struct{ Major, Minor int }

// ParseVersion reads "3.14.2", "3.14" or "v3.14.2".
func ParseVersion(s string) (Version, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	parts := strings.Split(s, ".")
	if len(parts) < 2 {
		return Version{}, fmt.Errorf("version %q: want MAJOR.MINOR[.PATCH]", s)
	}
	maj, err1 := strconv.Atoi(parts[0])
	mn, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || maj < 0 || mn < 0 {
		return Version{}, fmt.Errorf("version %q: want MAJOR.MINOR[.PATCH]", s)
	}
	return Version{maj, mn}, nil
}

// Less tells if v is an older release than w.
func (v Version) Less(w Version) bool {
	if v.Major != w.Major {
		return v.Major < w.Major
	}
	return v.Minor < w.Minor
}

func (v Version) String() string { return strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor) }

// MinGHES is the oldest GHES release that has all the API parts that
// JobVM uses. The limit is the just-in-time runner API
// (POST .../actions/runners/generate-jitconfig): the REST docs of GHES
// 3.10 list it, the docs of GHES 3.9 do not (docs/ghes.md, read
// 2026-11-28). The other parts (the workflow_job webhook, runner groups,
// the App manifest flow) are older.
var MinGHES = Version{3, 10}

// GHESRunnerMin is the minimum actions/runner version for each GHES
// release, from the GHES release page (docs/ghes.md, read 2026-11-28).
// A release that is not here has no known minimum.
var GHESRunnerMin = map[Version]string{
	{3, 19}: "2.328.0",
	{3, 20}: "2.330.0",
	{3, 21}: "2.331.0",
	{3, 22}: "2.334.0",
	{3, 23}: "2.337.0",
}

// RunnerOlder tells if the runner version a is older than b (both
// MAJOR.MINOR.PATCH, an optional "v"). A version that does not parse is
// not older.
func RunnerOlder(a, b string) bool {
	pa, oka := runnerParts(a)
	pb, okb := runnerParts(b)
	if !oka || !okb {
		return false
	}
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

func runnerParts(s string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(s), "v"), ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// WebFromAPI returns the web base URL that goes with a REST API base URL:
// https://HOST for https://HOST/api/v3 (GHES), https://SUBDOMAIN.ghe.com
// for https://api.SUBDOMAIN.ghe.com, and https://github.com for all
// other values (also "", the default API).
func WebFromAPI(api string) string {
	api = strings.TrimRight(strings.TrimSpace(api), "/")
	if base, ok := strings.CutSuffix(api, "/api/v3"); ok && base != "" {
		return base
	}
	if u, err := url.Parse(api); err == nil && u.Path == "" {
		if sub, ok := strings.CutPrefix(u.Host, "api."); ok && strings.HasSuffix(sub, ".ghe.com") {
			return u.Scheme + "://" + sub
		}
	}
	return "https://github.com"
}
