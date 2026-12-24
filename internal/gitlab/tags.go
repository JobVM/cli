// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

// The tag mapping (design section 7) and the install setting.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/textcut"
)

// secureURL tells if u is a GitLab URL that keeps the API token safe:
// https:// with a host, or http:// to a loopback host (tests and a local
// proxy). http:// to another host sends the token in clear text.
func secureURL(u string) bool {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" || p.Hostname() == "" {
		return false
	}
	switch p.Scheme {
	case "https":
		return true
	case "http":
		h := p.Hostname()
		if h == "localhost" {
			return true
		}
		ip := net.ParseIP(h)
		return ip != nil && ip.IsLoopback()
	}
	return false
}

// The reasons why a job with tags is not a JobVM job of this install.
const (
	// TagNone: no tag is a JobVM label. The job is for other runners.
	TagNone = "no_jobvm_tag"
	// TagMore: a JobVM tag and other tags. A runner takes a job only when
	// it has all tags of the job, and a JobVM runner has one tag.
	TagMore = "more_tags"
	// TagBad: the JobVM tag does not parse (internal/labels), or it has a
	// control character. The tag goes into the VM metadata as it is.
	TagBad = "bad_label"
)

// MapTags maps the tag_list of a GitLab job to JobVM labels. A GitLab
// job asks for a JobVM runner with exactly one tag in the JobVM label
// grammar, for example jobvm/cpu=4/ram=16. The labels are that one tag.
// why is one of the Tag* reasons when the job is not a JobVM job.
func MapTags(tags []string) (jobLabels []string, why string) {
	var vm, other []string
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if labels.IsJobVM([]string{t}) {
			vm = append(vm, t)
		} else {
			other = append(other, t)
		}
	}
	switch {
	case len(vm) == 0:
		return nil, TagNone
	case len(vm) > 1 || len(other) > 0:
		return nil, TagMore
	}
	if _, err := labels.Parse(vm); err != nil || strings.ContainsFunc(vm[0], unicode.IsControl) {
		return nil, TagBad
	}
	return vm, ""
}

// TagError tells what is wrong with the tags of a job that MapTags
// refuses, in the text of a GitHub job (internal/labels), or "". The text
// is one safe line of at most 300 bytes. why is the reason of MapTags.
func TagError(tags []string, why string) string {
	switch why {
	case TagMore:
		return "a JobVM job has exactly one tag; put all parts in it, for example jobvm/cpu=4/ram=16"
	case TagBad:
		if _, err := labels.Parse(tags); err != nil {
			return textcut.Bytes(textcut.Printable(err.Error()), 300)
		}
		return "the tag has a control character"
	}
	return ""
}

// RunnerName returns the earlier JobVM runner name of one tag in an
// install: jobvm-<install>-<12 hex of the SHA-256 of the tag>. The tag
// has characters that a name must not have, so the name has a hash. Two
// installs with the same name share this name (review 2026-11-28
// afternoon, finding 9): use Config.TagRunnerName.
func RunnerName(install, tag string) string {
	h := sha256.Sum256([]byte(tag))
	return fmt.Sprintf("jobvm-%s-%s", install, hex.EncodeToString(h[:6]))
}

// installID is the form of Config.InstallID.
var installID = regexp.MustCompile(`^[a-z0-9]{4,16}$`)

// TagRunnerName returns the runner name of one tag in this install:
// jobvm-<install>-<install ID>-<12 hex of the SHA-256 of the tag>. The
// install ID (Terraform: a hash of the project ID and the name) makes the
// name unique across installs. With no install ID (a Terraform module
// before the ID), it is RunnerName.
func (c *Config) TagRunnerName(tag string) string {
	if c.InstallID == "" {
		return RunnerName(c.Install, tag)
	}
	return RunnerName(c.Install+"-"+c.InstallID, tag)
}

// EarlierRunnerName returns the name of the runner of tag before the
// install ID (RunnerName), or "" with no install ID. The controller
// accepts that name for one release: the launch uses its stored token
// until the current runner has one, and the janitor deletes it when the
// current runner is in its place (prune.go, PruneRenamed).
func (c *Config) EarlierRunnerName(tag string) string {
	if c.InstallID == "" {
		return ""
	}
	return RunnerName(c.Install, tag)
}

// OwnRunnerName tells if name is a runner name of tag in this install:
// the current name, or the earlier name (earlier is then true).
func (c *Config) OwnRunnerName(name, tag string) (earlier, ok bool) {
	switch name {
	case c.TagRunnerName(tag):
		return false, true
	case c.EarlierRunnerName(tag):
		return name != "", name != ""
	}
	return false, false
}

// EarlierRunnerOf returns the earlier name of the runner of a credential
// request (Forge.Earlier): EarlierRunnerName of its one tag when name is
// the current name of that tag, else "". The launch asks for the current
// name (TagRunnerName).
func (c *Config) EarlierRunnerOf(name string, tags []string) string {
	jl, why := MapTags(tags)
	if why != "" || name != c.TagRunnerName(jl[0]) {
		return ""
	}
	return c.EarlierRunnerName(jl[0])
}

// Config is the GitLab setting of the controller (JOBVM_GITLAB, JSON;
// Terraform gitlab).
type Config struct {
	// URL is the GitLab web URL. Empty: DefaultURL.
	URL string `json:"url"`
	// Projects are the project paths (group/name) or numeric IDs that can
	// send jobs to JobVM. The repair poll reads their pending jobs.
	Projects []string `json:"projects"`
	// Groups are the group paths whose projects (also in subgroups) can
	// send jobs to JobVM.
	Groups []string `json:"groups"`
	// PollProjects limits the projects of one repair poll. 0: 20.
	PollProjects int `json:"poll_projects"`
	// UnprotectedRunners makes runners with access_level not_protected.
	UnprotectedRunners bool `json:"unprotected_runners"`
	// Install is the install name (Terraform name). The runner names
	// start with jobvm-INSTALL- (RunnerName). Empty: "jobvm".
	Install string `json:"install"`
	// InstallID is the install-unique part of the runner names
	// (TagRunnerName; Terraform: 8 hex of a hash of the project ID and the
	// name). Two installs with the same name then have other runner
	// names. Empty: the earlier names jobvm-INSTALL-HASH.
	InstallID string `json:"install_id"`
	// TokenSecretPrefix is the start of the IDs of the token secrets
	// (Terraform: NAME_gitlab-runner-). Empty: the tokens are in memory
	// only, and a new controller process resets them.
	TokenSecretPrefix string `json:"token_secret_prefix"`
	// Launch starts a VM for each waiting JobVM job (design phase 4,
	// Terraform gitlab.launch). False: the controller records the jobs
	// and launches no VM.
	Launch bool `json:"launch"`
	// WaitTimeoutS is the time in seconds that the runner on a VM waits
	// for a job (run-single --wait-timeout). 0: DefaultWaitTimeout.
	WaitTimeoutS int `json:"wait_timeout_s"`
	// CacheBucket is the GCS bucket of the GitLab cache
	// ([runners.cache.gcs]). Empty: no cache.
	CacheBucket string `json:"cache_bucket"`
	// Prune is the mode of the runner janitor (prune.go): PruneModeOff (the
	// default), PruneModePlan (an event with the plan, no delete) or
	// PruneModeDelete (the plan, then the delete of the items of an earlier
	// plan).
	Prune string `json:"prune"`
	// RotateDays is the age in days of a runner token after which the
	// rotation task gives the runner a new token. 0: no rotation on a
	// schedule (jobvm setup gitlab --rotate only).
	RotateDays int `json:"rotate_days"`
	// SpotRetry retries a GitLab job whose spot VM was preempted (the
	// limits of the GitHub re-run). It needs an API token with the scope
	// api. False: no retry.
	SpotRetry bool `json:"spot_retry"`
}

// The modes of Config.Prune.
const (
	PruneModeOff    = "off"
	PruneModePlan   = "plan"
	PruneModeDelete = "delete"
)

// Maintain tells if the maintain task has work: the runner janitor or
// the token rotation.
func (c *Config) Maintain() bool {
	return c != nil && ((c.Prune != "" && c.Prune != PruneModeOff) || c.RotateDays > 0)
}

// TargetOf returns the place of the runner that serves the project path
// p: the group of Groups with the longest match, else the project.
func (c *Config) TargetOf(p string) Target {
	if g := groupOf(c, p); g != "" {
		return Target{Type: GroupRunner, Path: g}
	}
	return Target{Type: ProjectRunner, Path: p}
}

// DefaultInstall is the default Config.Install.
const DefaultInstall = "jobvm"

// DefaultPollProjects is the default PollProjects.
const DefaultPollProjects = 20

// ParseConfig reads JOBVM_GITLAB. Empty: GitLab is off (nil).
func ParseConfig(s string) (*Config, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" {
		return nil, nil
	}
	var c Config
	if err := json.Unmarshal([]byte(s), &c); err != nil {
		return nil, fmt.Errorf("JOBVM_GITLAB: bad JSON: %w", err)
	}
	if c.URL == "" {
		c.URL = DefaultURL
	}
	c.URL = strings.TrimRight(c.URL, "/")
	if !secureURL(c.URL) {
		return nil, fmt.Errorf("JOBVM_GITLAB: url must start with https:// (http:// only for a loopback host), got %q", c.URL)
	}
	clean := func(in []string) []string {
		var out []string
		for _, p := range in {
			if p = strings.Trim(strings.TrimSpace(p), "/"); p != "" && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
		return out
	}
	c.Projects, c.Groups = clean(c.Projects), clean(c.Groups)
	if len(c.Projects) == 0 && len(c.Groups) == 0 {
		return nil, errors.New("JOBVM_GITLAB: no projects and no groups; JobVM takes no GitLab job")
	}
	if c.PollProjects <= 0 {
		c.PollProjects = DefaultPollProjects
	}
	if c.Install = strings.TrimSpace(c.Install); c.Install == "" {
		c.Install = DefaultInstall
	}
	if c.InstallID = strings.TrimSpace(c.InstallID); c.InstallID != "" && !installID.MatchString(c.InstallID) {
		return nil, fmt.Errorf("JOBVM_GITLAB: install_id %q, want 4 to 16 lower case letters and digits", c.InstallID)
	}
	if w := c.WaitTimeoutS; w != 0 && (w < 10 || w > 3600) {
		return nil, fmt.Errorf("JOBVM_GITLAB: wait_timeout_s %d, want 10 to 3600", w)
	}
	if c.CacheBucket != "" && !agentBucket.MatchString(c.CacheBucket) {
		return nil, fmt.Errorf("JOBVM_GITLAB: cache_bucket %q is not a bucket name", c.CacheBucket)
	}
	switch c.Prune = strings.TrimSpace(c.Prune); c.Prune {
	case "":
		c.Prune = PruneModeOff
	case PruneModeOff, PruneModePlan, PruneModeDelete:
	default:
		return nil, fmt.Errorf("JOBVM_GITLAB: prune %q, want off, plan or delete", c.Prune)
	}
	if c.RotateDays < 0 || c.RotateDays > 3650 {
		return nil, fmt.Errorf("JOBVM_GITLAB: rotate_days %d, want 0 to 3650", c.RotateDays)
	}
	if c.TokenSecretPrefix != "" && !ValidSecretPrefix(c.TokenSecretPrefix) {
		return nil, fmt.Errorf("JOBVM_GITLAB: token_secret_prefix %q is not a valid secret ID start", c.TokenSecretPrefix)
	}
	return &c, nil
}

// Allowed tells if a job of this project can use JobVM: the path or the
// ID is in Projects, or the path is in a group of Groups. The match
// ignores case, as GitLab paths do.
func (c *Config) Allowed(path string, id int64) bool {
	if c == nil {
		return false
	}
	p := strings.ToLower(strings.Trim(path, "/"))
	for _, x := range c.Projects {
		if (p != "" && strings.ToLower(x) == p) || (id != 0 && x == strconv.FormatInt(id, 10)) {
			return true
		}
	}
	for _, g := range c.Groups {
		if p != "" && strings.HasPrefix(p, strings.ToLower(g)+"/") {
			return true
		}
	}
	return false
}
