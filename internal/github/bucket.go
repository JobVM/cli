// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// The rate-limit bucket of a GitHub answer (docs/observability.md,
// "GitHub rate-limit buckets").
//
// What decides the bucket:
//
//   - The token does not. All calls of the controller for one
//     installation use the same token: the installation token of the App
//     (or the static token of a development credential). The controller
//     has no registration token. The JIT config, the runner delete and
//     the reads go out with the same Authorization header (Client.send,
//     Pool.do).
//   - GitHub does. On a test install on GCE with one static token, the
//     answers had two remaining-calls sequences. Both had the header
//     X-RateLimit-Resource "core". All writes (the JIT config, the runner
//     deletes) were in one sequence. Most reads were in the other, but
//     some reads (runner lists, GETs with 404) were in the write sequence,
//     also from the same code path a second before or after
//     (docs/research/tm27-gce-cancel-2026-12-01.md, "Regression on
//     dev181"). The two sequences had different reset times.
//   - The resource name alone thus does not tell the two sequences apart.
//     The reset time does: GitHub gives one fixed X-RateLimit-Reset for
//     one window of one bucket.
//
// RateResource gives the header value when the header is there. With no
// header, it gives "core" for a read (GET), and else "unlabeled:" and the
// endpoint class. Sequences puts each answer of one token and one
// resource in the read or the write sequence by its reset time. The
// reserve, the budget guard and the rank of the pool use only the read
// sequence of the core resource, per credential and installation.

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var endpoints = []struct {
	method string
	re     *regexp.Regexp
	name   string
}{
	{"POST", regexp.MustCompile(`/actions/runners/generate-jitconfig$`), "generate_jitconfig"},
	{"GET", regexp.MustCompile(`/actions/runners$`), "list_runners"},
	{"DELETE", regexp.MustCompile(`/actions/runners/\d+$`), "delete_runner"},
	{"GET", regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/jobs/\d+$`), "get_job"},
	{"POST", regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/jobs/\d+/rerun$`), "rerun_job"},
	{"POST", regexp.MustCompile(`^/app/installations/\d+/access_tokens$`), "installation_token"},
	{"GET", regexp.MustCompile(`^/app/hook/deliveries$`), "list_deliveries"},
	{"GET", regexp.MustCompile(`^/app/installations$`), "list_installations"},
	{"POST", regexp.MustCompile(`^/app/hook/deliveries/\d+/attempts$`), "redeliver"},
	{"POST", regexp.MustCompile(`^/app-manifests/[^/]+/conversions$`), "app_manifest"},
}

// Endpoint returns a short, low-cardinality name (the endpoint class) for
// a GitHub API call. The query and any GHES /api/v3 prefix do not count.
// "other" for a call with no class.
func Endpoint(method, path string) string {
	path, _, _ = strings.Cut(path, "?")
	path = strings.TrimPrefix(path, "/api/v3")
	for _, e := range endpoints {
		if e.method == method && e.re.MatchString(path) {
			return e.name
		}
	}
	return "other"
}

// UnlabeledPrefix starts the resource of an answer to a write (not a
// GET) with no X-RateLimit-Resource header. The rest is
// the endpoint class, for example "unlabeled:generate_jitconfig".
const UnlabeledPrefix = "unlabeled:"

// RateResource is the rate-limit resource of an answer, for the metrics
// and for the buckets of the pool and of the reserve:
//
//   - the X-RateLimit-Resource header, when the answer has it;
//   - "core" for a read (GET) with no header;
//   - else UnlabeledPrefix and the endpoint class, for example
//     "unlabeled:generate_jitconfig".
func RateResource(method, path string, h http.Header) string {
	if r := strings.TrimSpace(h.Get("X-RateLimit-Resource")); r != "" {
		return r
	}
	if method == http.MethodGet {
		return "core"
	}
	return UnlabeledPrefix + Endpoint(method, path)
}

// The names of the two rate-limit sequences of one token and one
// resource (Sequences). They are the values of the label "sequence" of the
// rate-limit gauges.
const (
	SequenceRead  = "read"
	SequenceWrite = "write"
)

// Sequences tells the rate-limit sequence of each answer of one token
// (one credential and one installation) and one resource. The caller
// holds a lock. The zero value is ready.
//
// GitHub gives one fixed reset time for one window of one bucket. The
// rules:
//
//   - A write (not a GET) is in the write sequence.
//   - A GET with the reset time of the read sequence is in the read
//     sequence.
//   - A GET with another reset time, while the read sequence is in its
//     window, is not in the read sequence: it is in the write sequence.
//   - A GET with no reset time, or with no read sequence in its window,
//     starts the read sequence (also a new window of it).
//   - A start in the wrong sequence corrects itself: when a write has the
//     reset time of the read sequence, and a GET of another live reset
//     time came, the two change places.
//
// With one bucket for all calls (as GitHub documents it), all answers
// have the same reset time, and the read sequence gets each GET answer.
type Sequences struct {
	read, write, other Bucket
}

// Add puts the answer b of a call with method in its sequence, and
// returns the sequence name.
func (s *Sequences) Add(method string, b Bucket) string {
	if method != http.MethodGet {
		b.Sequence = SequenceWrite
		if same(s.other, b) {
			s.other = Bucket{}
		}
		if same(s.read, b) && live(s.other, b.Seen) {
			// The read sequence started with a GET of the write
			// sequence. The other GET is the real read sequence.
			s.read, s.other = s.other, Bucket{}
			s.read.Sequence = SequenceRead
		}
		s.write = b
		return SequenceWrite
	}
	if b.Reset.IsZero() || same(s.read, b) || !live(s.read, b.Seen) {
		// The read sequence, or a new window of it.
		b.Sequence = SequenceRead
		s.read = b
		return SequenceRead
	}
	if same(s.read, s.write) && live(s.write, b.Seen) && live(b, b.Seen) {
		// The read slot holds a GET of the known write sequence. This
		// live GET has another reset time, so it is the read sequence.
		if s.read.Seen.After(s.write.Seen) {
			s.write = s.read
			s.write.Sequence = SequenceWrite
		}
		b.Sequence = SequenceRead
		s.read, s.other = b, Bucket{}
		return SequenceRead
	}
	b.Sequence = SequenceWrite
	if same(s.write, b) {
		s.write = b
	} else {
		s.other = b
	}
	return SequenceWrite
}

// Read returns the last answer of the read sequence. ok is false when
// none is known.
func (s *Sequences) Read() (b Bucket, ok bool) { return s.read, !s.read.Seen.IsZero() }

// Write returns the last answer of the write sequence. ok is false when
// none is known.
func (s *Sequences) Write() (b Bucket, ok bool) { return s.write, !s.write.Seen.IsZero() }

// same tells if a known bucket a has the reset time of b.
func same(a, b Bucket) bool {
	return !a.Seen.IsZero() && !a.Reset.IsZero() && a.Reset.Unix() == b.Reset.Unix()
}

// live tells if a known bucket is in its window at now.
func live(a Bucket, now time.Time) bool {
	return !a.Seen.IsZero() && a.Reset.After(now)
}

type tokenKey struct{}

type tokenOf struct {
	cred string
	inst int64
}

// withToken marks the GitHub call of ctx with the token that makes it: the
// name of the pool credential and the installation (Pool.do). The
// telemetry reads it (TokenOf).
func withToken(ctx context.Context, cred string, inst int64) context.Context {
	return context.WithValue(ctx, tokenKey{}, tokenOf{cred, inst})
}

// TokenOf returns the token of a GitHub call (the context of the HTTP
// request): the name of the pool credential and the installation. It is
// "" and 0 for a call with no pool. The name comes from the configuration
// (for example "jobvm-1", "app-123" or "token"); it is not a secret.
func TokenOf(ctx context.Context) (cred string, inst int64) {
	v, _ := ctx.Value(tokenKey{}).(tokenOf)
	return v.cred, v.inst
}

type jwtAppKey struct{}

// withJWTApp marks a GitHub call of ctx as a call with the JWT of the App
// with the ID app.
func withJWTApp(ctx context.Context, app int64) context.Context {
	return context.WithValue(ctx, jwtAppKey{}, app)
}

// JWTAppOf returns the App ID of a call with an App JWT (the context of
// the HTTP request), or 0. GitHub counts the JWT calls of each App in a
// bucket of that App. The telemetry keeps the rate-limit sequences of
// each App apart with it. The App ID is not a secret.
func JWTAppOf(ctx context.Context) int64 {
	v, _ := ctx.Value(jwtAppKey{}).(int64)
	return v
}
