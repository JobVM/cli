// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Bucket is one rate-limit bucket, as GitHub reports it in the
// X-RateLimit-* response headers. GitHub counts installation tokens per
// installation, and calls with the App JWT per App.
type Bucket struct {
	Resource  string    `json:"resource"` // RateResource: core, graphql, ..., or unlabeled:CLASS
	Limit     int64     `json:"limit"`
	Remaining int64     `json:"remaining"`
	Used      int64     `json:"used"`
	Reset     time.Time `json:"reset"`
	Seen      time.Time `json:"seen"` // the time of the answer
	// Sequence is SequenceRead or SequenceWrite (Sequences, bucket.go).
	Sequence string `json:"sequence,omitempty"`
}

// parseBucket reads the X-RateLimit-* headers of the answer to a call
// with method and path. The resource is RateResource. ok is false when
// the answer has no rate-limit headers.
func parseBucket(method, path string, h http.Header, now time.Time) (b Bucket, ok bool) {
	if h == nil {
		return b, false
	}
	rem, err := strconv.ParseInt(h.Get("X-RateLimit-Remaining"), 10, 64)
	if err != nil {
		return b, false
	}
	b.Remaining = rem
	b.Limit, _ = strconv.ParseInt(h.Get("X-RateLimit-Limit"), 10, 64)
	b.Used, _ = strconv.ParseInt(h.Get("X-RateLimit-Used"), 10, 64)
	if r, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		b.Reset = time.Unix(r, 0).UTC()
	}
	b.Resource = RateResource(method, path, h)
	b.Seen = now
	return b, true
}

// rateLimited tells if an answer is a primary or a secondary rate limit,
// and when to try again. The rules come from
// https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api:
//   - primary: 403 or 429 and x-ratelimit-remaining is 0; wait until x-ratelimit-reset.
//   - secondary: wait retry-after seconds when the header is there; else
//     until x-ratelimit-reset when remaining is 0; else at least one minute.
func rateLimited(status int, h http.Header, message string, now time.Time) (bool, time.Time) {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return false, time.Time{}
	}
	if h == nil {
		h = http.Header{}
	}
	ra, rem := strings.TrimSpace(h.Get("Retry-After")), strings.TrimSpace(h.Get("X-RateLimit-Remaining"))
	msg := strings.ToLower(message)
	if status == http.StatusForbidden && ra == "" && rem != "0" &&
		!strings.Contains(msg, "rate limit") && !strings.Contains(msg, "abuse detection") {
		return false, time.Time{} // a permission error
	}
	var at time.Time
	if ra != "" {
		if s, err := strconv.Atoi(ra); err == nil && s >= 0 {
			if s == 0 {
				s = 1
			}
			if s > 86400 {
				s = 86400
			}
			at = now.Add(time.Duration(s) * time.Second)
		} else if t, err := http.ParseTime(ra); err == nil && t.After(now) {
			at = t.UTC()
		}
	}
	if rem == "0" {
		if r, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			if rt := time.Unix(r, 0).UTC(); rt.After(now) && rt.After(at) {
				at = rt
			}
		}
	}
	if at.IsZero() {
		at = now.Add(time.Minute)
	}
	return true, at
}

// IsRateLimited tells if err is a rate-limit answer from GitHub, or the
// pool error when all credentials for an owner are rate limited.
func IsRateLimited(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.RateLimited
}
