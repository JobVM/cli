// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

// The GitLab webhook: the signature check and the Job Hook payload.
//
// GitLab 19.1 and later sign a webhook with a signing token (GA in 19.1;
// in 19.0 behind the feature flag webhook_signing_token). The format is
// the Standard Webhooks specification (GitLab docs, "Webhooks", read
// 2026-11-28):
//
//   - The headers webhook-id and webhook-timestamp come on each request.
//     The header webhook-signature comes only with a signing token.
//   - The signed content is "{webhook-id}.{webhook-timestamp}.{body}".
//   - The signature is HMAC-SHA256, base64, with the prefix "v1,". The
//     header can hold more signatures, separated by spaces.
//   - The signing token starts with "whsec_". The key is the base64
//     decode of the rest.
//
// The legacy secret token (header X-Gitlab-Token) is a plain shared
// value. It does not cover the body, so JobVM does not accept it
// (design section 6). A GitLab that cannot sign gets the repair poll only.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// The webhook headers.
const (
	HeaderEvent     = "X-Gitlab-Event"
	HeaderID        = "webhook-id"
	HeaderTimestamp = "webhook-timestamp"
	HeaderSignature = "webhook-signature"
)

// EventJob is the X-Gitlab-Event value of a job event.
const EventJob = "Job Hook"

// SecretPrefix is the prefix of a GitLab signing token.
const SecretPrefix = "whsec_"

// DefaultTolerance is the largest difference between webhook-timestamp
// and the clock of the controller (replay protection). The Standard
// Webhooks libraries use 5 minutes.
const DefaultTolerance = 5 * time.Minute

// signingKey returns the HMAC key of a signing token. A token with the
// prefix whsec_ is base64. A token without the prefix is the key itself
// (a test or a self-made secret).
func signingKey(secret []byte) ([]byte, bool) {
	s := strings.TrimSpace(string(secret))
	if s == "" {
		return nil, false
	}
	rest, ok := strings.CutPrefix(s, SecretPrefix)
	if !ok {
		return []byte(s), true
	}
	k, err := base64.StdEncoding.DecodeString(rest)
	if err != nil || len(k) == 0 {
		return nil, false
	}
	return k, true
}

// Sign returns the webhook-signature value for one message ("v1,"
// and the base64 HMAC). Tests and the fake GitLab use it.
func Sign(secret []byte, id string, ts time.Time, body []byte) string {
	k, ok := signingKey(secret)
	if !ok {
		return ""
	}
	return "v1," + base64.StdEncoding.EncodeToString(mac(k, id, strconv.FormatInt(ts.Unix(), 10), body))
}

func mac(key []byte, id, ts string, body []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(id))
	m.Write([]byte{'.'})
	m.Write([]byte(ts))
	m.Write([]byte{'.'})
	m.Write(body)
	return m.Sum(nil)
}

// Header is the part of an HTTP header that the check reads.
type Header interface{ Get(string) string }

// VerifySignature checks the Standard Webhooks signature of a GitLab
// webhook. It is false for an empty secret, a missing header, a timestamp
// outside tolerance of now, or no matching v1 signature.
func VerifySignature(secret []byte, h Header, body []byte, now time.Time, tolerance time.Duration) bool {
	key, ok := signingKey(secret)
	if !ok {
		return false
	}
	id, ts, sigs := h.Get(HeaderID), h.Get(HeaderTimestamp), h.Get(HeaderSignature)
	if id == "" || ts == "" || sigs == "" {
		return false
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	if tolerance <= 0 {
		tolerance = DefaultTolerance
	}
	if d := now.Sub(time.Unix(sec, 0)); d > tolerance || d < -tolerance {
		return false
	}
	want := mac(key, id, ts, body)
	for _, s := range strings.Fields(sigs) {
		v, b64, ok := strings.Cut(s, ",")
		if !ok || v != "v1" {
			continue
		}
		got, err := base64.StdEncoding.DecodeString(b64)
		if err == nil && hmac.Equal(got, want) {
			return true
		}
	}
	return false
}

// JobHook is the part of the Job Hook payload that JobVM reads. The
// payload has no tags of the job itself: runner.tags are the tags of the
// runner that took the job. The controller reads the job tags with the
// API (Client.Job, tag_list).
type JobHook struct {
	ObjectKind   string `json:"object_kind"` // "build"
	Ref          string `json:"ref"`
	BuildID      int64  `json:"build_id"`
	BuildName    string `json:"build_name"`
	BuildStage   string `json:"build_stage"`
	BuildStatus  string `json:"build_status"`
	CreatedAt    string `json:"build_created_at"`
	StartedAt    string `json:"build_started_at"`
	FinishedAt   string `json:"build_finished_at"`
	PipelineID   int64  `json:"pipeline_id"`
	ProjectID    int64  `json:"project_id"`
	ProjectName  string `json:"project_name"`
	RetriesCount int    `json:"retries_count"`
	Project      struct {
		ID                int64  `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
		WebURL            string `json:"web_url"`
	} `json:"project"`
	Runner *struct {
		ID          int64    `json:"id"`
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
	} `json:"runner"`
}

// Path returns the project path (group/sub/name). Older payloads have
// only project_name, which has spaces around the slashes on some versions.
func (j JobHook) Path() string {
	if j.Project.PathWithNamespace != "" {
		return j.Project.PathWithNamespace
	}
	return strings.ReplaceAll(j.ProjectName, " / ", "/")
}

// ParseJobHook reads a Job Hook body.
func ParseJobHook(body []byte) (*JobHook, error) {
	var j JobHook
	if err := json.Unmarshal(body, &j); err != nil {
		return nil, err
	}
	if j.ProjectID == 0 {
		j.ProjectID = j.Project.ID
	}
	return &j, nil
}

// The neutral actions of provider.JobEvent.
const (
	ActionQueued     = "queued"
	ActionInProgress = "in_progress"
	ActionCompleted  = "completed"
	ActionWaiting    = "waiting"
)

// Action maps a GitLab job status to the neutral action. Only pending
// waits for a runner ("queued"). created is not in the queue: each job
// of a pipeline starts with it, and a job of a later stage keeps it until
// the stages before it end. GitLab sends a job event for both
// (app/models/ci/build.rb at v19.7.0-ee: after_create, and the
// transition to pending).
func Action(status string) string {
	switch status {
	case "pending":
		return ActionQueued
	case "preparing", "running":
		return ActionInProgress
	case "success", "failed", "canceled", "canceling", "skipped":
		return ActionCompleted
	case "created", "manual", "scheduled", "waiting_for_resource", "waiting_for_callback":
		return ActionWaiting
	}
	return status
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, f := range []string{time.RFC3339Nano, "2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700"} {
		if t, err := time.Parse(f, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
