// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

// The metadata of a VM for a GitLab job (design phase 3). The agent block
// "jobvm gitlab runner" of startup.sh reads these keys. The launch task
// (server/gitlab_launch.go) calls VMMetadata.

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/provider"
)

// The metadata keys of a GitLab job VM, in addition to MetaForgeURL and
// MetaForge.
//
// MetaTokenFetch is the one-time nonce of the token fetch, and
// MetaTokenURL is the controller URL (the audience of the VM identity
// token). At boot, the agent sends the nonce and its identity token to
// POST TokenFetchPath on the controller, and it gets the runner token
// once (server/gitlab_fetch.go). The nonce alone gives no token: the
// controller also checks the identity of the VM.
const (
	MetaWaitTimeout = "jobvm-gitlab-wait-timeout"
	MetaCacheBucket = "jobvm-gitlab-cache-bucket"
	MetaProjectID   = "jobvm-gitlab-project-id"
	MetaJobHint     = "jobvm-gitlab-job-id"
	MetaTag         = "jobvm-gitlab-tag"
	MetaTokenFetch  = "jobvm-runner-token-fetch"
	MetaTokenURL    = "jobvm-runner-token-url"
)

// TokenFetchPath is the controller route of the one-time token fetch.
const TokenFetchPath = "/gitlab/runner-token"

// DefaultWaitTimeout is the time that the runner on the VM waits for a
// job (run-single --wait-timeout). A VM that gets no job powers off.
const DefaultWaitTimeout = 120 * time.Second

// VMJob is the GitLab job that starts a VM. The runner of a tag set can
// take any job of the tag set, so JobID is a hint: the VM can run another
// job of the same tag (design section 3, "The cost of option A").
type VMJob struct {
	ProjectID int64
	JobID     int64
	Tag       string // the one JobVM tag of the job (MapTags)
	// FetchNonce is the one-time nonce of the token fetch of this VM
	// (MetaTokenFetch). Required.
	FetchNonce string
}

// VMOptions are the install settings of a GitLab job VM.
type VMOptions struct {
	// WaitTimeout is the wait for a job, 10 s to 1 h. 0: DefaultWaitTimeout.
	WaitTimeout time.Duration
	// CacheBucket is the GCS bucket of the GitLab cache. Empty: no cache.
	CacheBucket string
	// TokenURL is the controller URL of the token fetch (MetaTokenURL).
	// Required.
	TokenURL string
}

// githubKeys are the install metadata keys that only a GitHub job uses.
// VMMetadata removes them, and each key with a prefix in githubPrefixes.
var githubKeys = []string{
	"jobvm-jit-config", "jobvm-github-host", "jobvm-github-web", "jobvm-runner-download-url",
	"jobvm-runner-version", "jobvm-installation-id", "jobvm-fail-reason", "jobvm-pool",
	"jobvm-license-notice", "jobvm-optimize-notice",
	// The janitor relaunches a lost GitHub job from jobvm-labels. A GitLab
	// VM has its tag in MetaTag.
	"jobvm-labels",
	// The runner token of the releases before the one-time fetch. The
	// metadata must never have a token (TM-1).
	MetaRunnerToken,
}

// githubPrefixes: the JobVM cache server talks the GitHub cache protocol.
// The GitLab runner writes its own cache to GCS (MetaCacheBucket).
var githubPrefixes = []string{"jobvm-cache-", "jobvm-docker-cache"}

func isGitHubKey(k string) bool {
	return slices.Contains(githubKeys, k) || slices.ContainsFunc(githubPrefixes, func(p string) bool { return strings.HasPrefix(k, p) })
}

var _ provider.PoolForge = (*Forge)(nil)

// PoolMetadata implements provider.PoolForge. It returns the creation
// metadata of a GitLab warm pool VM from base without changing base. It
// keeps jobvm-pool (so the agent waits for a job) and the agent loader
// keys, drops GitHub-only keys and any credential or fetch nonce, and
// sets jobvm-forge=gitlab and jobvm-isolation=strict.
func (f *Forge) PoolMetadata(base map[string]string) map[string]string {
	md := make(map[string]string, len(base)+2)
	for k, v := range base {
		if k != "jobvm-pool" && (isGitHubKey(k) || k == MetaTokenFetch || k == MetaTokenURL || k == MetaForgeURL) {
			continue
		}
		md[k] = v
	}
	md[MetaForge] = "gitlab"
	md["jobvm-isolation"] = "strict"
	return md
}

// The checks of the agent (startup.sh) on the same values. The agent
// checks them again; a value that it refuses stops the VM.
var (
	agentURL    = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~/-]*)?$`)
	agentToken  = regexp.MustCompile(`^[A-Za-z0-9_.-]{8,512}$`)
	agentBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,220}[a-z0-9]$`)
	agentNonce  = regexp.MustCompile(`^[A-Za-z0-9_-]{22,64}$`)
)

// ValidNonce tells if s has the form of a fetch nonce (the pattern of
// the agent).
func ValidNonce(s string) bool { return agentNonce.MatchString(s) }

// ValidToken tells if s has the characters of a runner token that the
// agent accepts.
func ValidToken(s string) bool { return agentToken.MatchString(s) }

// AgentPatterns returns the patterns of the values that the agent
// (startup.sh) checks too, by name: url, token, bucket and nonce. A test of
// internal/agent compares them with startup.sh. The test is there, not
// here, because internal/gitlab goes to the CLI mirror and internal/agent
// does not.
func AgentPatterns() map[string]string {
	return map[string]string{"url": agentURL.String(), "token": agentToken.String(), "bucket": agentBucket.String(),
		"nonce": agentNonce.String()}
}

// VMMetadata returns the metadata of a VM for the GitLab job j. base is
// the metadata of the install and the launcher (it is not changed). The
// result has no GitHub keys, the keys of AgentConfig, the GitLab keys of
// the agent (the tag in MetaTag, the fetch nonce and the controller URL),
// and jobvm-isolation=strict: the runner token serves more than one job,
// so a job must not read it (design section 5, rule 3). The result never
// has the runner token: the agent fetches it once from the controller
// (TM-1). c must still have a valid token: the launch checks that the
// store has one. With the egress allow list of strict isolation, the
// GitLab host (and the GCS host for the cache) are added to
// jobvm-strict-egress-allow. An error never has the token in it.
func (f *Forge) VMMetadata(base map[string]string, c provider.RunnerCredential, j VMJob, o VMOptions) (map[string]string, error) {
	if c.Scope != provider.ScopeLabelSet {
		return nil, fmt.Errorf("gitlab: VM metadata: credential scope %q, want %q", c.Scope, provider.ScopeLabelSet)
	}
	if !agentToken.MatchString(c.Secret) {
		return nil, errors.New("gitlab: VM metadata: the runner token is empty or has characters that the agent refuses")
	}
	if l, why := MapTags([]string{j.Tag}); why != "" || len(l) != 1 {
		return nil, fmt.Errorf("gitlab: VM metadata: tag %q is not one JobVM tag (%s)", j.Tag, why)
	}
	if !agentNonce.MatchString(j.FetchNonce) {
		return nil, errors.New("gitlab: VM metadata: no valid token fetch nonce")
	}
	if !agentURL.MatchString(o.TokenURL) {
		return nil, fmt.Errorf("gitlab: VM metadata: the token fetch needs an https controller URL with no user or query, not %q", o.TokenURL)
	}
	agent := f.AgentConfig(c)
	web := agent[MetaForgeURL]
	if !agentURL.MatchString(web) {
		return nil, fmt.Errorf("gitlab: VM metadata: the agent needs an https GitLab URL with no user or query, not %q", web)
	}
	wait := o.WaitTimeout
	if wait == 0 {
		wait = DefaultWaitTimeout
	}
	if wait < 10*time.Second || wait > time.Hour || wait%time.Second != 0 {
		return nil, fmt.Errorf("gitlab: VM metadata: wait timeout %s, want whole seconds from 10s to 1h", wait)
	}
	if o.CacheBucket != "" && !agentBucket.MatchString(o.CacheBucket) {
		return nil, fmt.Errorf("gitlab: VM metadata: %q is not a bucket name", o.CacheBucket)
	}

	md := make(map[string]string, len(base)+8)
	for k, v := range base {
		if isGitHubKey(k) {
			continue
		}
		md[k] = v
	}
	for k, v := range agent {
		md[k] = v
	}
	md["jobvm-isolation"] = "strict"
	md[MetaTag] = j.Tag
	md[MetaTokenFetch] = j.FetchNonce
	md[MetaTokenURL] = o.TokenURL // the audience of the VM identity token, as is
	md[MetaWaitTimeout] = strconv.Itoa(int(wait / time.Second))
	if o.CacheBucket != "" {
		md[MetaCacheBucket] = o.CacheBucket
	}
	if j.ProjectID > 0 {
		md[MetaProjectID] = strconv.FormatInt(j.ProjectID, 10)
	}
	if j.JobID > 0 {
		md[MetaJobHint] = strconv.FormatInt(j.JobID, 10)
	}
	if md["jobvm-strict-egress"] == "allowlist" {
		u, _ := url.Parse(web) // agentURL matched: it parses
		hosts := []string{u.Host}
		if o.CacheBucket != "" {
			hosts = append(hosts, "storage.googleapis.com")
		}
		md["jobvm-strict-egress-allow"] = addHosts(md["jobvm-strict-egress-allow"], hosts...)
	}
	return md, nil
}

// addHosts adds the hosts to a comma list of hosts, with no duplicates.
func addHosts(list string, hosts ...string) string {
	var out []string
	for _, h := range strings.Split(list, ",") {
		if h = strings.TrimSpace(h); h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for _, h := range hosts {
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return strings.Join(out, ",")
}
