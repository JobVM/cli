// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package vmnames makes and reads the VM and runner names of an install.
// It is a pure package (no cloud SDK, no launcher code), so that the jobvm
// CLI can use it without the closed launcher (the design notes).
package vmnames

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/jobvm/cli/provider"
)

// Names makes and reads the VM names of one install. Each name starts with
// the prefix "<install ID>-". The default install "jobvm" keeps the old
// names (jobvm-<job ID>), so an upgrade does not change them. An install
// with the name "jobvm-byo" makes jobvm-byo-<job ID>.
//
// The name formats after the prefix:
//
//	<job>              the VM of a job (attempt 1)
//	<job>-a<n>         attempt n of a job (swap.go)
//	<job>-f            the fail runner of a job (failrunner.go)
//	<job>(-a<n>)-h     the hedge VM of a slow insert (hedge.go)
//	<job>-sticky-a<n>  the sticky disk of a job (a disk, not a VM)
//	r<run>-<k>         a pre-start VM of a workflow run (server/prestart.go)
//	p-<pool>-<6 hex>   a warm pool VM
//	s<id>-<request>    a scale set VM
//	s<id>-t<unix>-<k>  a scale set top-up VM
//	g<project>-<job>(-a<n>)  the VM of a GitLab job (docs/gitlab.md)
//
// The longest name is the sticky disk: 19 + 1 + 19 + 10 = 49 characters.
// The GCE limit is 63 (provider.InstallMaxLen).
//
// The zero Names is the default install.
type Names struct {
	install string
	job     *regexp.Regexp // <job>(-a<n>)?(-h)?
	fail    *regexp.Regexp // <job>-f
	pre     *regexp.Regexp // r<run>-<k>
	pool    *regexp.Regexp // p-<pool>-<6 hex>
	scale   *regexp.Regexp // s<id>-<request>, s<id>-t<unix>-<k>
	gitlab  *regexp.Regexp // g<project>-<job>(-a<n>)?
	any     *regexp.Regexp // all formats of VM names
}

var namesCache sync.Map // install ID -> Names

// NamesFor returns the Names of an install name. The name goes through
// provider.InstallID. An empty name is the default install.
func NamesFor(install string) Names {
	id := provider.InstallID(install)
	if v, ok := namesCache.Load(id); ok {
		return v.(Names)
	}
	p := regexp.QuoteMeta(id + "-")
	n := Names{
		install: id,
		job:     regexp.MustCompile(`^` + p + `([0-9]+)(?:-a([0-9]+))?(?:-h)?$`),
		fail:    regexp.MustCompile(`^` + p + `[0-9]+-f$`),
		pre:     regexp.MustCompile(`^` + p + `r[0-9]+-[0-9]+$`),
		pool:    regexp.MustCompile(`^` + p + `p-[a-z0-9-]+-[0-9a-f]{6}$`),
		scale:   regexp.MustCompile(`^` + p + `s[0-9]+-(?:t[0-9]+-)?[0-9]+$`),
		gitlab:  regexp.MustCompile(`^` + p + `g([0-9]+)-([0-9]+)(?:-a([0-9]+))?$`),
		any:     regexp.MustCompile(`^` + p + `(?:[0-9]+(?:-a[0-9]+)?(?:-f|-h)?|p-[a-z0-9-]+-[0-9a-f]{6}|s[0-9]+-(?:t[0-9]+-)?[0-9]+|r[0-9]+-[0-9]+|g[0-9]+-[0-9]+(?:-a[0-9]+)?)$`),
	}
	namesCache.Store(id, n)
	return n
}

func (n Names) get() Names {
	if n.install == "" {
		return NamesFor(provider.DefaultInstall)
	}
	return n
}

// Install returns the install ID.
func (n Names) Install() string { return n.get().install }

// Prefix returns the name prefix of the install, for example "jobvm-".
func (n Names) Prefix() string { return n.get().install + "-" }

// Job returns the VM name for a job. The name is also the runner name.
func (n Names) Job(jobID int64) string { return n.Prefix() + strconv.FormatInt(jobID, 10) }

// Attempt returns the VM name for attempt a of a job. Attempt 1 has the
// name of Job.
func (n Names) Attempt(jobID int64, a int) string {
	if a <= 1 {
		return n.Job(jobID)
	}
	return fmt.Sprintf("%s-a%d", n.Job(jobID), a)
}

// Hedge returns the VM and runner name of the hedge VM of a job VM name
// (hedge.go): the name with "-h". It is "" for a name that is not a job
// VM name (Job or Attempt) of this install, or that is a hedge name already.
func (n Names) Hedge(name string) string {
	if _, _, ok := n.ParseJob(name); !ok || strings.HasSuffix(name, "-h") {
		return ""
	}
	return name + "-h"
}

// Prestart returns the VM and runner name of pre-start k of a workflow
// run (server/prestart.go).
func (n Names) Prestart(runID int64, k int) string {
	return fmt.Sprintf("%sr%d-%d", n.Prefix(), runID, k)
}

// IsPrestart tells if a name is the name of a pre-start VM of this install.
func (n Names) IsPrestart(name string) bool { return n.get().pre.MatchString(name) }

// IsScaleSet tells if a name is the name of a scale set VM of this
// install (ScaleSet or ScaleSetTopUp).
func (n Names) IsScaleSet(name string) bool { return n.get().scale.MatchString(name) }

// IsPool tells if a name is the name of a warm pool VM of this install.
func (n Names) IsPool(name string) bool { return n.get().pool.MatchString(name) }

// Fail returns the VM and runner name of the fail runner of a job.
func (n Names) Fail(jobID int64) string { return n.Job(jobID) + "-f" }

// StickyDisk returns the sticky disk name of a job. The attempt number
// keeps the name unique while the disk of an earlier VM is deleted.
func (n Names) StickyDisk(jobID int64, attempt int) string {
	return fmt.Sprintf("%s-sticky-a%d", n.Job(jobID), max(attempt, 1))
}

// Pool returns a new warm pool VM name: <prefix>p-<pool>-<6 hex>. The pool
// name is cut so that the name has 63 characters at most.
func (n Names) Pool(pool string) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	p := n.Prefix() + "p-"
	if limit := 63 - len(p) - 7; len(pool) > limit {
		pool = pool[:limit]
	}
	return p + pool + "-" + hex.EncodeToString(b)
}

// ScaleSet returns the VM name for a scale set job request.
func (n Names) ScaleSet(scaleSetID int, requestID int64) string {
	return fmt.Sprintf("%ss%d-%d", n.Prefix(), scaleSetID, requestID)
}

// ScaleSetTopUp returns the name of an extra scale set VM (scaleset topUp).
func (n Names) ScaleSetTopUp(scaleSetID int, unix int64, k int) string {
	return fmt.Sprintf("%ss%d-t%d-%d", n.Prefix(), scaleSetID, unix, k)
}

// ParseJob returns the job ID and the attempt of a job VM name of this
// install (Job or Attempt, also with the hedge suffix "-h"). Other names
// give ok false.
func (n Names) ParseJob(name string) (jobID int64, attempt int, ok bool) {
	m := n.get().job.FindStringSubmatch(name)
	if m == nil {
		return 0, 0, false
	}
	var err error
	jobID, err = strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	attempt = 1
	if m[2] != "" {
		attempt, err = strconv.Atoi(m[2])
		if err != nil || attempt < 1 {
			return 0, 0, false
		}
	}
	return jobID, attempt, true
}

// GitLab returns the VM name for attempt a of the GitLab job jobID of
// the project projectID. The "g" keeps the name apart from a GitHub job
// VM name: the IDs of the two forges can be the same number.
func (n Names) GitLab(projectID, jobID int64, a int) string {
	name := fmt.Sprintf("%sg%d-%d", n.Prefix(), projectID, jobID)
	if a > 1 {
		name += fmt.Sprintf("-a%d", a)
	}
	return name
}

// ParseGitLab returns the project ID, the job ID and the attempt of a
// GitLab job VM name of this install. Other names give ok false.
func (n Names) ParseGitLab(name string) (projectID, jobID int64, attempt int, ok bool) {
	m := n.get().gitlab.FindStringSubmatch(name)
	if m == nil {
		return 0, 0, 0, false
	}
	var err error
	projectID, err = strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, 0, 0, false
	}
	jobID, err = strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return 0, 0, 0, false
	}
	attempt = 1
	if m[3] != "" {
		attempt, err = strconv.Atoi(m[3])
		if err != nil || attempt < 1 {
			return 0, 0, 0, false
		}
	}
	return projectID, jobID, attempt, true
}

// IsFail tells if a name is the name of a fail runner of this install.
func (n Names) IsFail(name string) bool { return n.get().fail.MatchString(name) }

// Mine tells if a name is a VM or runner name of this install (all
// formats of Names). A name of another install gives false.
//
// The prefixes of two installs can overlap: "jobvm-" is the start of
// "jobvm-byo-". The formats after the prefix stop most of these cases. A
// delete must still check the install label of the VM
// (provider.SameInstall). For a VM with no labels (a deleted VM), see
// Exact.
func (n Names) Mine(name string) bool { return n.get().any.MatchString(name) }

// Exact tells if a name is a VM or runner name of this install (Mine), and
// no install with a longer ID can make the same name. Only such a name
// tells the install of a VM that has no labels any more (a deleted VM).
//
// Example: the install "jobvm" makes the pre-start VM "jobvm-r2-41234567890"
// (run 2, VM 41234567890). The install "jobvm-r2" makes the same name for
// job 41234567890. Thus the name is not exact for "jobvm". The job VM name
// "jobvm-41234567890" is exact: no longer install ID can make it.
//
// A longer install ID is the ID of this install, "-", and the parts of the
// name up to a later "-". It must be a valid install ID
// (provider.InstallID, at most provider.InstallMaxLen characters).
func (n Names) Exact(name string) bool {
	n = n.get()
	if !n.Mine(name) {
		return false
	}
	rest := name[len(n.Prefix()):]
	for i := 0; i < len(rest); i++ {
		if rest[i] != '-' {
			continue
		}
		id := n.install + "-" + rest[:i]
		if len(id) > provider.InstallMaxLen {
			break
		}
		if provider.InstallID(id) == id && NamesFor(id).Mine(name) {
			return false
		}
	}
	return true
}
