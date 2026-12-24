// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

// RunsOn label compatibility. A workflow that uses RunsOn labels runs on
// JobVM without a change. The controller translates the RunsOn keys into
// JobVM keys here, before the normal parse. docs/runson-compat.md has the
// decision table: each key is mapped, ignored with a log line, or rejected.
//
// Label syntax (https://runs-on.com/configuration/job-labels/, read
// 2026-11-21):
//
//	runs-on=${{ github.run_id }}/runner=2cpu-linux-x64
//	runs-on=${{ github.run_id }},cpu=4,ram=16,family=m8a+m8i-flex
//	runs-on/fleet=linux-small/env=production
//	runs-on: [runs-on=${{ github.run_id }}, cpu=4, family=m7a]
//
// The value of runs-on= is a uniqueness token (usually the run ID). JobVM
// does not use it. The runner registers with the full job label, so
// GitHub still matches the runner to this job only.

import (
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jobvm/cli/internal/docsurl"
)

// RunsOnPrefix is the label prefix of RunsOn.
const RunsOnPrefix = "runs-on"

var runsOnOff atomic.Bool // zero value: RunsOn labels are on

// SetRunsOn turns the RunsOn labels on or off for this process. Off: a
// job with only RunsOn labels is not a JobVM job. The controller sets it
// from JOBVM_RUNSON_LABELS (Terraform variable runson_labels).
func SetRunsOn(on bool) { runsOnOff.Store(!on) }

// RunsOnEnabled tells if the RunsOn labels are on.
func RunsOnEnabled() bool { return !runsOnOff.Load() }

var (
	noteLog atomic.Pointer[slog.Logger]
	noted   sync.Map // note id -> true
)

// SetLogger sets the logger for the notes about RunsOn keys that JobVM
// ignores or changes. Nil means slog.Default().
func SetLogger(l *slog.Logger) { noteLog.Store(l) }

// Note is one message about a RunsOn key that JobVM ignores or changes.
type Note struct {
	ID  string // the same ID is logged once per process
	Msg string
}

func logNotes(notes []Note) {
	for _, n := range notes {
		if _, dup := noted.LoadOrStore(n.ID, true); dup {
			continue
		}
		l := noteLog.Load()
		if l == nil {
			l = slog.Default()
		}
		l.Info("labels: runs-on: "+n.Msg, "note", n.ID)
	}
}

// FromRunsOn translates RunsOn "key=value" parts (the runners of a
// repository config, internal/repoconfig) into JobVM parts, with the
// rules of a RunsOn job label. The caller logs the notes (LogNotes).
func FromRunsOn(parts []string) ([]string, []Note, error) { return translateRunsOn(parts) }

// LogNotes logs each note once per process.
func LogNotes(notes []Note) { logNotes(notes) }

// isRunsOnHead tells if the lower-case label starts a RunsOn label set.
// The bare label "runs-on" is not one: the RunsOn docs do not show it.
func isRunsOnHead(lower string) bool {
	return strings.HasPrefix(lower, RunsOnPrefix+"=") || strings.HasPrefix(lower, RunsOnPrefix+"/")
}

// splitRunsOn splits a RunsOn label into its parts. RunsOn accepts "/" and
// "," between the parts. The first part (runs-on=ID or runs-on) is dropped.
func splitRunsOn(l string) []string {
	parts := strings.FieldsFunc(l, func(r rune) bool { return r == '/' || r == ',' })
	if len(parts) > 0 {
		parts = parts[1:]
	}
	return parts
}

// runsOnFlags are the RunsOn keys that can stand without a value.
var runsOnFlags = map[string]bool{"nested-virt": true}

// awsRegion matches an AWS region name, for example eu-west-1.
var awsRegion = regexp.MustCompile(`^[a-z]{2}(-gov|-iso[a-z]*)?-[a-z]+-\d+$`)

// translateRunsOn turns RunsOn "key=value" parts into JobVM parts.
func translateRunsOn(parts []string) ([]string, []Note, error) {
	type kv struct{ k, v string }
	var in []kv
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		k, v, ok := strings.Cut(p, "=")
		k = strings.ToLower(strings.TrimSpace(k))
		if !ok {
			if !runsOnFlags[k] {
				return nil, nil, NoValueError(p)
			}
			v = "true"
		}
		in = append(in, kv{k, strings.TrimSpace(v)})
	}

	// First pass: the facts that the family mapping needs.
	var (
		archHint string // "x64", "arm64" or "" (not given)
		hasCPU   bool
		hasGPU   bool
		pool     string
		tmpfs    bool
	)
	for _, p := range in {
		switch p.k {
		case "arch", "image", "runner":
			if a := archOf(p.k, p.v); a != "" {
				archHint = a
			}
		case "cpu":
			hasCPU = true
		case "gpu":
			hasGPU = true
		case "pool":
			pool = p.v
		case "extras":
			tmpfs = tmpfs || slices.Contains(strings.Split(strings.ToLower(p.v), "+"), "tmpfs")
		case "tmpfs":
			tmpfs = tmpfs || p.v == "true"
		}
	}

	var out, extras []string
	var notes []Note
	add := func(k, v string) { out = append(out, k+"="+v) }
	ignore := func(id, msg string) { notes = append(notes, Note{ID: id, Msg: msg}) }

	if pool != "" {
		// RunsOn: "All other labels are ignored". A JobVM fleet with a warm
		// pool is the same idea. env= stays: it routes the job.
		for _, p := range in {
			switch p.k {
			case "pool":
				add("fleet", p.v)
			case "env":
				add("env", p.v)
			default:
				ignore("pool-other-keys", "pool= is set; the other keys are ignored, as in RunsOn")
			}
		}
		return out, notes, nil
	}

	for _, p := range in {
		k, v := p.k, p.v
		lv := strings.ToLower(v)
		switch k {
		case RunsOnPrefix:
			// A second runs-on=ID part: a uniqueness token only.
		case "family":
			m := mapFamilies(v, archHint)
			notes = append(notes, m.notes...)
			if len(m.families) > 0 {
				add("family", strings.Join(m.families, "+"))
			}
			if m.arch != "" && archHint == "" {
				add("arch", m.arch)
			}
			if m.cpu > 0 && !hasCPU {
				add("cpu", strconv.Itoa(m.cpu))
			}
			if m.gpu != "" && !hasGPU {
				add("gpu", m.gpu)
			}
			if m.localSSD {
				if tmpfs {
					ignore("family-nvme-tmpfs", "extras=tmpfs replaces the local NVMe of the family, as in RunsOn")
				} else {
					add("local-ssd", "true")
				}
			}
		case "spot":
			switch lv {
			case "true", "yes", "1", "on":
				// RunsOn: spot=true is the default. JobVM keeps the install default.
			case "price-capacity-optimized", "pco", "capacity-optimized", "co",
				"capacity-optimized-prioritized", "cop":
				add("spot", StrategyPriceCapacity)
			case "lowest-price", "lp":
				add("spot", StrategySpotFirst)
			default:
				add("spot", v) // false, or a JobVM strategy name
			}
		case "volume":
			gb, vnotes, err := parseVolume(v)
			if err != nil {
				return nil, nil, err
			}
			notes = append(notes, vnotes...)
			if gb > 0 {
				add("disk", strconv.Itoa(gb))
			}
		case "disk":
			if _, err := strconv.Atoi(v); err == nil {
				add("disk", v) // the JobVM meaning: size in GB
			} else {
				ignore("disk-"+lv, fmt.Sprintf("disk=%s is ignored (RunsOn v3 ignores it too; use volume=)", v))
			}
		case "ami":
			if strings.HasPrefix(lv, "ami-") {
				ignore("ami", "ami= names an AWS image; JobVM uses the default image of the job")
			} else {
				add("image", v)
			}
		case "sticky":
			sv, snotes, err := parseRunsOnSticky(v)
			if err != nil {
				return nil, nil, err
			}
			notes = append(notes, snotes...)
			add("sticky", sv)
		case "extras":
			for _, x := range strings.Split(lv, "+") {
				x = strings.TrimSpace(x)
				switch x {
				case "":
				case "s3-cache":
					// The JobVM cache is on for each job by default. With
					// cache_mode=opt-in, this label turns it on (docs/cache.md).
					extras = append(extras, "cache")
				case "ecr-cache":
					extras = append(extras, "docker-cache")
				case "ecr-pull-through":
					ignore("extra-ecr-pull-through", "extras=ecr-pull-through: JobVM registry mirrors are set for the whole install")
				case "efs":
					ignore("extra-efs", "extras=efs is ignored: JobVM has no shared network volume")
				case "git-cache":
					ignore("extra-git-cache", docsurl.Links("extras=git-cache: the JobVM checkout mirror is on for each job (docs/git-cache.md); nothing to do"))
				case "apt-cache":
					ignore("extra-apt-cache", "extras=apt-cache is ignored: JobVM does not have it yet")
				case "diagnostics":
					ignore("extra-diagnostics", "extras=diagnostics is ignored: use jobvm logs")
				case "tmpfs", "otel", "local-ssd", "localssd", "nvme", "nested-virt", "nested-virtualization",
					"kvm", "docker-cache", "ebpf", "no-ebpf", "no-telemetry", "no-build-cache", "go-cache", "ccache", "no-git-cache", "no-action-cache", "no-tar-wrapper", "no-zstd-wrapper", "container-tar-wrapper", "thp-madvise", "docker-nosync", "cache", "no-cache",
					"profiling", "no-profiling", "cpu-profile", "no-cpu-profile", "offcpu", "no-offcpu",
					"exec-trace", "no-exec-trace", "disk-io", "no-disk-io", "sched", "no-sched",
					"containers", "no-containers", "packages", "no-packages", "tests", "no-tests", "no-gpu",
					"flows", "no-flows", "inventory", "no-inventory", "unsafe-io", "no-unsafe-io", "obi", "no-obi", "no-summary", "summary-private", "build", "no-build", "cache-use", "no-cache-use",
					"build-gradle", "no-build-gradle", "build-bazel", "no-build-bazel", "build-turbo", "no-build-turbo", "build-go", "no-build-go":
					extras = append(extras, x)
				default:
					ignore("extra-unknown-"+x, "extras="+x+" is not known; ignored")
				}
			}
		case "ssd":
			add("local-ssd", v)
		case "private":
			switch lv {
			case "true", "false":
				add("private", lv)
			default:
				return nil, nil, fmt.Errorf("labels: private must be true or false, got %s", quoted(v))
			}
		case "pool":
			add("fleet", v)
		case "debug":
			// The same key: pause on failure (docs/debug.md).
			add("debug", v)
		case "region":
			if awsRegion.MatchString(lv) {
				ignore("region-aws", "region="+lv+" is an AWS region; JobVM uses the install region")
			} else {
				add("region", v)
			}
		default:
			// The same key in both products (cpu, ram, image, ssh, retry,
			// env, runner, fleet, nested-virt), or a JobVM key. An unknown
			// key gives an error in Spec.set.
			add(k, v)
		}
	}
	if len(extras) > 0 {
		add("extras", strings.Join(extras, "+"))
	}
	return out, notes, nil
}

// archOf returns the arch that an arch=, image= or runner= value names.
func archOf(k, v string) string {
	v = strings.ToLower(v)
	switch k {
	case "arch":
		switch v {
		case "x64", "amd64", "x86_64":
			return "x64"
		case "arm64", "aarch64":
			return "arm64"
		}
	case "image", "runner":
		switch {
		case strings.HasSuffix(v, "-arm64"):
			return "arm64"
		case strings.HasSuffix(v, "-x64"):
			return "x64"
		}
	}
	return ""
}

var (
	volSize = regexp.MustCompile(`^(\d+)(gb|gib|g)?$`)
	volType = map[string]bool{"gp2": true, "gp3": true, "io1": true, "io2": true, "st1": true, "sc1": true, "standard": true}
	volPerf = regexp.MustCompile(`^\d+(mbs|iops)$`)
)

// parseVolume reads the RunsOn volume= value: size:type:throughput:iops,
// each part optional, in any order. Only the size has a JobVM meaning.
func parseVolume(v string) (int, []Note, error) {
	var gb int
	var notes []Note
	for _, t := range strings.Split(strings.ToLower(v), ":") {
		t = strings.TrimSpace(t)
		switch {
		case t == "":
		case volSize.MatchString(t):
			n, err := posInt("volume size", volSize.FindStringSubmatch(t)[1], 10, 65536)
			if err != nil {
				return 0, nil, err
			}
			gb = n
		case t == "gp2" || t == "gp3":
			// General purpose SSD: the family default disk type is the same class.
		case volType[t]:
			notes = append(notes, Note{"volume-type-" + t, "volume type " + t + " is ignored: JobVM uses the default disk type of the machine family"})
		case volPerf.MatchString(t):
			notes = append(notes, Note{"volume-perf", "volume throughput and IOPS are ignored"})
		default:
			return 0, nil, fmt.Errorf("labels: volume part %s is not a size, a type, a throughput (125mbs) or IOPS (3000iops)", quoted(t))
		}
	}
	return gb, notes, nil
}

// parseRunsOnSticky reads [name:]size[:type][:throughput][:iops][:rate]
// and returns the JobVM value NAME:GB.
func parseRunsOnSticky(v string) (string, []Note, error) {
	toks := strings.Split(strings.ToLower(strings.TrimSpace(v)), ":")
	name, size := "default", ""
	rest := toks
	if len(toks) > 0 && !volSize.MatchString(toks[0]) {
		name, rest = toks[0], toks[1:]
	}
	var notes []Note
	for i, t := range rest {
		if i == 0 && volSize.MatchString(t) {
			size = volSize.FindStringSubmatch(t)[1]
			continue
		}
		if t != "" {
			notes = append(notes, Note{"sticky-extra", "sticky disk type, throughput, IOPS and rate are ignored"})
			break
		}
	}
	if size == "" {
		return name, notes, nil
	}
	return name + ":" + size, notes, nil
}
