// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/pages"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/machine"
)

// --- Images -------------------------------------------------------------

type image struct {
	Name              string    `json:"name"`
	Family            string    `json:"family"`
	Status            string    `json:"status"`
	Architecture      string    `json:"architecture"`
	CreationTimestamp time.Time `json:"creationTimestamp"`
	Deprecated        *struct {
		State string `json:"state"`
	} `json:"deprecated"`
	Labels map[string]string `json:"labels"`
}

// GitLabRunnerLabel is the image label of the gitlab-runner of a lite
// image (images/runner.pkr.hcl): "yes" with JOBVM_GITLAB_RUNNER=1, else
// "no". An image of an earlier version has no label.
const GitLabRunnerLabel = "gitlab-runner"

// gitlabLaunch tells if the install launches GitLab VMs (JOBVM_GITLAB
// with launch true).
func (c *Checker) gitlabLaunch() bool {
	raw := c.F.Get("JOBVM_GITLAB", "")
	if raw == "" {
		return false
	}
	var v struct {
		Launch bool `json:"launch"`
	}
	return json.Unmarshal([]byte(raw), &v) == nil && v.Launch
}

// gitlabIdentity is the check gcp.gitlab-identity: the GitLab VMs have
// their own service account (JOBVM_GITLAB_RUNNER_SA, Terraform
// gitlab.tf), not the runner service account of the GitHub VMs. The
// GitLab cache rights are on that account only (review 2026-11-28
// afternoon, finding 8). The check reads only the env of the controller.
func (c *Checker) gitlabIdentity(context.Context) provider.Result {
	gl, runner := c.F.Get("JOBVM_GITLAB_RUNNER_SA", ""), c.F.Get("JOBVM_RUNNER_SA", "")
	switch {
	case gl == "":
		r := warn("terraform apply with this module version (gitlab.tf makes NAME-gitlab-runner)",
			"the controller has no JOBVM_GITLAB_RUNNER_SA: the GitLab VMs use the runner service account of the GitHub VMs")
		r.Details = []string{"with gitlab.cache_bucket, a GitHub job in standard isolation can then read and write the GitLab cache"}
		return r
	case gl == runner:
		return fail("set JOBVM_GITLAB_RUNNER_SA to the GitLab runner service account (terraform apply)",
			"JOBVM_GITLAB_RUNNER_SA is the runner service account %s: the GitHub VMs get the GitLab rights", gl)
	}
	return pass("the GitLab VMs use %s, the GitHub VMs %s", gl, cmp.Or(runner, "the default account"))
}

// gitlabImage is the check gcp.gitlab-image: the default runner images
// of the install have gitlab-runner (the image label). Only an install
// with gitlab.launch = true has this check. A GitLab VM with no
// gitlab-runner powers off at once, and its job gets no runner.
//
// The x64 image always counts: a tag with no arch= is x64. The arm64
// image counts only when a GitLab tag asks for arm64 (review 2026-11-28
// afternoon, finding 13). The check reads the tags of the JobVM runners
// of the install in GitLab (gitlab.Setup.RunnerTags). When it cannot
// read them, an arm64 image with no gitlab-runner is a warning, not a
// failure.
func (c *Checker) gitlabImage(ctx context.Context) provider.Result {
	refs := []struct{ arch, env string }{{"x64", "JOBVM_IMAGE_X64"}, {"arm64", "JOBVM_IMAGE_ARM64"}}
	r := pass("the runner images have gitlab-runner (image label %s=yes)", GitLabRunnerLabel)
	seen, denied := 0, 0
	tagsUnknown := false
	for _, x := range refs {
		ref := c.F.Get(x.env, "")
		if ref == "" {
			r.Details = append(r.Details, x.arch+": "+x.env+" not set")
			continue
		}
		var st provider.Status
		var line string
		var im image
		if err := c.API.Get(ctx, computeAPI+imagePath(ref), &im); err != nil {
			st, line = provider.Warn, fmt.Sprintf("%s: %s: cannot read the image (gcp.images has the error)", x.arch, lastPart(ref))
			if IsDenied(err) {
				denied++
				st, line = provider.Skip, fmt.Sprintf("%s: %s: not checked, no permission to read the image", x.arch, lastPart(ref))
			}
		} else {
			seen++
			v, ok := im.Labels[GitLabRunnerLabel]
			switch {
			case v == "yes":
				st, line = provider.Pass, fmt.Sprintf("%s: %s has gitlab-runner", x.arch, im.Name)
			case ok:
				st, line = provider.Fail, fmt.Sprintf("%s: %s has no gitlab-runner (label %s=%s)", x.arch, im.Name, GitLabRunnerLabel, v)
			case im.Labels["image-flavor"] == "full" || im.Labels["image-flavor"] == "slim":
				st, line = provider.Fail, fmt.Sprintf("%s: %s is a %s image: these images have no gitlab-runner", x.arch, im.Name, im.Labels["image-flavor"])
			default:
				st, line = provider.Warn, fmt.Sprintf("%s: %s has no label %s (an image of an earlier version, or not a JobVM lite image)", x.arch, im.Name, GitLabRunnerLabel)
			}
		}
		if x.arch == "arm64" && st != provider.Pass {
			asks, err := c.gitlabArm64Tags(ctx)
			switch {
			case err != nil:
				if st == provider.Fail {
					st, tagsUnknown = provider.Warn, true
				}
				line += "; the doctor cannot tell if a GitLab tag asks for arm64: " + err.Error()
			case len(asks) == 0:
				st = provider.Pass
				line += "; no GitLab runner tag asks for arm64, so no GitLab VM uses this image (a tag with arch=arm64 gets no runner)"
			default:
				line += "; the GitLab tags " + strings.Join(asks, ", ") + " ask for arm64"
			}
		}
		r.Status = core.Worse(r.Status, st)
		r.Details = append(r.Details, line)
	}
	switch {
	case r.Status == provider.Fail:
		r.Reason = "gitlab.launch is true, but a runner image has no gitlab-runner: its GitLab VMs power off at once"
		r.Fix = "build the lite image with JOBVM_GITLAB_RUNNER=1 ./build.sh in images/, or set gitlab.launch = false"
	case r.Status == provider.Warn && tagsUnknown:
		r.Reason = "the arm64 runner image has no gitlab-runner, and the doctor cannot read the GitLab runner tags: a GitLab job with arch=arm64 gets no runner"
		r.Fix = "build the arm64 lite image with JOBVM_GITLAB_RUNNER=1 ./build.sh, or run the doctor with access to the GitLab token secret"
	case r.Status == provider.Warn:
		r.Reason = "the doctor cannot tell if a runner image has gitlab-runner"
		r.Fix = "rebuild the lite image of this version with JOBVM_GITLAB_RUNNER=1 (it sets the image label gitlab-runner=yes)"
	case r.Status == provider.Skip:
		r.Reason = fmt.Sprintf("%d runner images not checked: no permission to read them", denied)
	case seen == 0:
		r = skip("no runner image is set (JOBVM_IMAGE_X64, JOBVM_IMAGE_ARM64)")
	}
	return r
}

// gitlabTagReads limits the runner details that gcp.gitlab-image reads.
const gitlabTagReads = 50

// gitlabArm64Tags returns the GitLab tags of the JobVM runners of the
// install that ask for arm64 (labels.Parse; a label profile of a
// repository is not read). An error tells that the doctor cannot read
// the tags. The check reads the tags once (memo).
func (c *Checker) gitlabArm64Tags(ctx context.Context) ([]string, error) {
	v, err := c.memo("gitlab-arm64-tags", func() (any, error) {
		read := c.GitLabTags
		if read == nil {
			read = c.gitlabRunnerTags
		}
		tags, err := read(ctx)
		if err != nil {
			return nil, err
		}
		var asks []string
		for _, t := range tags {
			if s, err := labels.Parse([]string{t}); err == nil && s.Arch == "arm64" {
				asks = append(asks, t)
			}
		}
		return asks, nil
	})
	if err != nil {
		return nil, err
	}
	asks, _ := v.([]string)
	return asks, nil
}

// gitlabRunnerTags reads the tags of the JobVM runners of the install in
// GitLab with the API token of the controller. The token stays in memory.
func (c *Checker) gitlabRunnerTags(ctx context.Context) ([]string, error) {
	gl := c.F.GitLab(c.API)
	switch {
	case gl == nil || gl.URL == "":
		return nil, errors.New("no GitLab setting")
	case gl.Token == nil:
		return nil, errors.New("no access to the GitLab token secret")
	}
	tok, err := gl.Token(ctx)
	if err != nil {
		return nil, errors.New("cannot read the GitLab token secret")
	}
	cfg := &gitlab.Config{URL: gl.URL, Projects: gl.Projects, Groups: gl.Groups, Install: cmp.Or(gl.Install, gitlab.DefaultInstall), InstallID: gl.InstallID}
	client := &gitlab.Client{BaseURL: cfg.URL, Token: gitlab.Token(strings.TrimSpace(tok)), HTTP: c.HTTP}
	tags, more, err := (&gitlab.Setup{Client: client, Cfg: cfg}).RunnerTags(ctx, gitlabTagReads)
	if err != nil {
		return nil, fmt.Errorf("cannot read the GitLab runners: %w", err)
	}
	if more {
		return nil, fmt.Errorf("more than %d JobVM runners in GitLab", gitlabTagReads)
	}
	return tags, nil
}

// imagePath turns an image or family reference into an API path.
func imagePath(ref string) string {
	ref = strings.TrimPrefix(ref, "https://www.googleapis.com/compute/v1/")
	ref = strings.TrimPrefix(ref, computeAPI)
	return ref
}

// selfDenied tells that Google refused a read of the controller account
// itself (the console). For an image this is a fault: the controller
// reads the image at each launch, and a refused read fails the launch
// (gcp.imageCache). The API also answers 403 for a rate limit.
func (c *Checker) selfDenied(err error) bool {
	return c.Self && IsDenied(err) && strings.Contains(strings.ToLower(err.Error()), "permission")
}

func (c *Checker) images(ctx context.Context) provider.Result {
	refs := []struct{ arch, env, ref, want string }{
		{"x64", "JOBVM_IMAGE_X64", c.F.Get("JOBVM_IMAGE_X64", ""), "X86_64"},
		{"arm64", "JOBVM_IMAGE_ARM64", c.F.Get("JOBVM_IMAGE_ARM64", ""), "ARM64"},
	}
	maxAge := time.Duration(c.F.IntParam("image-max-days", 30)) * 24 * time.Hour
	r := pass("x64 and arm64 images are ready")
	unread, project := 0, ""
	for _, x := range refs {
		if x.ref == "" {
			r.Status = core.Worse(r.Status, provider.Skip)
			r.Details = append(r.Details, x.arch+": "+x.env+" not set")
			continue
		}
		var im image
		err := c.API.Get(ctx, computeAPI+imagePath(x.ref), &im)
		if c.selfDenied(err) {
			r.Status, project = provider.Fail, strings.TrimPrefix(imageProject(x.ref, c.F.Project), "projects/")
			r.Details = append(r.Details, r.ReadErrors.Line(fmt.Sprintf("%s: %s: the controller has no permission to read the image (%v)", x.arch, lastPart(x.ref), err)))
			r.Items = append(r.Items, provider.Item{Name: x.arch, ID: lastPart(x.ref), Problem: "The controller has no permission to read the image.", Severity: provider.High})
			continue
		}
		if IsDenied(err) {
			unread++
			r.Status = core.Worse(r.Status, provider.Skip)
			r.Details = append(r.Details, r.ReadErrors.Line(fmt.Sprintf("%s: %s: not checked, no permission to read the image (%v)", x.arch, lastPart(x.ref), err)))
			continue
		}
		if err != nil {
			r.Status = provider.Fail
			r.Details = append(r.Details, r.ReadErrors.Line(fmt.Sprintf("%s: %s: %v", x.arch, lastPart(x.ref), err)))
			r.Items = append(r.Items, core.FactItem(provider.High, r.Details[len(r.Details)-1]))
			continue
		}
		was := r.Status
		r.Status = provider.Pass // of this image
		age := c.now().Sub(im.CreationTimestamp)
		line := fmt.Sprintf("%s: %s, %s, %s old", x.arch, im.Name, strings.ToLower(im.Architecture), core.Short(age))
		switch {
		case im.Status != "READY":
			r.Status = provider.Fail
			line += ", status " + im.Status
		case im.Architecture != "" && im.Architecture != x.want:
			r.Status = provider.Fail
			line += ", wrong arch (want " + strings.ToLower(x.want) + ")"
		case im.Deprecated != nil && im.Deprecated.State != "" && im.Deprecated.State != "ACTIVE":
			r.Status = core.Worse(r.Status, provider.Warn)
			line += ", " + strings.ToLower(im.Deprecated.State)
		case age > maxAge:
			r.Status = core.Worse(r.Status, provider.Warn)
			line += ", older than " + core.Short(maxAge)
		case im.Architecture == "":
			r.Status = core.Worse(r.Status, provider.Warn)
			line += ", no arch field"
		}
		r.Details = append(r.Details, line)
		if r.Status != provider.Pass {
			r.Items = append(r.Items, core.FactItem(core.SeverityOf(r.Status), line))
		}
		r.Status = core.Worse(was, r.Status)
	}
	switch r.Status {
	case provider.Fail:
		r.Reason = "an image is missing, not ready or has the wrong arch"
		r.Fix = "correct image_x64 or image_arm64 in main.tf and run terraform apply, or build the image again (images/README.md)"
		if project != "" {
			r.Reason = "the controller cannot read an image: each launch with it fails"
			r.Fix = "grant roles/compute.imageUser on project " + project + " to " + c.F.ControllerSA()
		}
	case provider.Warn:
		r.Reason = "an image is old or not fully described"
		r.Fix = docsurl.Links("rebuild the images with Packer (images/README.md): they get the security updates and the present runner version. With the public images, upgrade JobVM (docs/upgrade.md)")
	case provider.Skip:
		r.Reason = "image settings unknown"
		if unread > 0 {
			r.Reason = fmt.Sprintf("%d images not checked: no permission to read them", unread)
		}
	}
	return r
}

// --- Quota --------------------------------------------------------------

// QuotaConfigOf builds the quota configuration from the facts: the
// controller env (catalog, spot strategy, egress, images) and the CLI
// parameters max-vms, vm-cpus, vm-disk-gb and families.
func QuotaConfigOf(f *Facts) QuotaConfig {
	c := &Checker{F: f}
	// The same machine settings as the launcher (see gcp.NewSizer). A bad
	// value falls back to the defaults here; the controller refuses it.
	fb, err := machine.ParseFallback(f.Get("JOBVM_MACHINE_FALLBACK", ""))
	if err != nil {
		fb = machine.FallbackAuto
	}
	sz := machine.Sizer{Fallback: fb, FamiliesX64: splitList(f.Get("JOBVM_DEFAULT_FAMILIES_X64", "")),
		FamiliesArm64: splitList(f.Get("JOBVM_DEFAULT_FAMILIES_ARM64", ""))}
	sz.FastIOPS, sz.FastMBps = fastPerf(f)
	sz.DefaultIOPS, _ = strconv.Atoi(strings.TrimSpace(f.Get("JOBVM_DISK_DEFAULT_IOPS", "0")))
	sz.DefaultMBps, _ = strconv.Atoi(strings.TrimSpace(f.Get("JOBVM_DISK_DEFAULT_MBPS", "0")))
	disk := f.IntParam("vm-disk-gb", 0)
	if disk == 0 {
		// disk_default_gb of the install (JOBVM_DISK_DEFAULT_GB).
		disk, _ = strconv.Atoi(strings.TrimSpace(f.Get("JOBVM_DISK_DEFAULT_GB", "0")))
	}
	return QuotaConfig{
		Sizer:        sz,
		Region:       f.Region,
		PeakJobs:     f.IntParam("max-vms", 10),
		CPU:          f.IntParam("vm-cpus", 0),
		DiskGB:       disk,
		Families:     f.Params["families"],
		NoARM:        f.Service != nil && f.Env["JOBVM_IMAGE_X64"] != "" && f.Env["JOBVM_IMAGE_ARM64"] == "",
		CatalogJSON:  f.Get("JOBVM_CATALOG", ""),
		SpotStrategy: f.Get("JOBVM_SPOT_STRATEGY", ""),
		ExternalIP:   c.egressMode() == "external_ip",
	}
}

// QuotaReportOf computes the need of the install and reads the quotas.
// events reads the QUOTA_EXCEEDED events of the controller service.
func QuotaReportOf(ctx context.Context, api API, f *Facts, now func() time.Time, events bool) (*QuotaReport, error) {
	need, err := Needs(QuotaConfigOf(f))
	if err != nil {
		return nil, err
	}
	r := &QuotaReader{API: ShareReads(api, QuotaReadParallel), Project: f.Project, Now: now}
	if events {
		r.Service = f.ServiceName()
	}
	return r.Read(ctx, need)
}

func (c *Checker) quota(ctx context.Context) provider.Result {
	rep, err := c.quotaReport(ctx, c.F.Region)
	if err != nil {
		return c.apiErr("quotas", err)
	}
	return QuotaResult(rep, c.F.Project, c.F.Region, c.now())
}

// QuotaResult turns a quota report into a doctor result: FAIL when one
// default job does not fit, WARN when the planned peak does not fit or
// the controller hit QUOTA_EXCEEDED, else PASS. The details hold each
// quota, the recent events, the open requests and the gcloud commands.
func QuotaResult(rep *QuotaReport, project, region string, now time.Time) provider.Result {
	peak := rep.Need.Config.PeakJobs
	r := provider.Result{Status: rep.Status}
	var short, fails []string
	for _, l := range rep.Lines {
		r.Details = append(r.Details, string(l.Status)+" "+l.Text())
		switch l.Status {
		case provider.Fail:
			fails = append(fails, l.Key.String())
		case provider.Warn:
			short = append(short, l.Key.String())
		}
	}
	for _, w := range rep.Need.Workloads {
		if w.Err != "" {
			r.Details = append(r.Details, w.Name+": "+w.Err)
		}
	}
	if rep.InfoErr != nil {
		r.Details = append(r.Details, r.ReadErrors.Line("Cloud Quotas API: "+core.Trunc(rep.InfoErr.Error(), 120)+
			" (limits of vm_family and Hyperdisk quotas not read; fix: gcloud services enable cloudquotas.googleapis.com --project="+project+")"))
	}
	exceeded, pinned := 0, map[string]bool{}
	for _, e := range rep.Events {
		r.Details = append(r.Details, core.Short(rep.Since)+": "+e.Text(now))
		switch e.Kind {
		case "QUOTA_EXCEEDED":
			exceeded += e.Count
		case RegionLabelWait:
			pinned[e.Region] = true
		}
	}
	if rep.EventsErr != nil {
		r.Details = append(r.Details, r.ReadErrors.Line("QUOTA_EXCEEDED events: "+core.Trunc(rep.EventsErr.Error(), 100)))
	}
	keys := map[QuotaKey]bool{}
	for _, l := range rep.Lines {
		keys[l.Key] = true
	}
	for _, p := range rep.Prefs {
		if keys[p.Key()] || p.State() == "pending" {
			d := fmt.Sprintf("request %s: %s, asked %s, granted %s", p.ID, p.State(), num(p.Preferred), grantedText(p))
			if p.StateDetail != "" {
				d += " (" + core.Trunc(p.StateDetail, 60) + ")"
			}
			r.Details = append(r.Details, d)
		}
	}
	if rep.PrefErr != nil {
		r.Details = append(r.Details, r.ReadErrors.Line(prefErrLine(rep.PrefErr)))
	}
	reqs, notes := rep.requests()
	r.Details = append(r.Details, notes...)
	for _, q := range reqs {
		r.Details = append(r.Details, askLine(q, project))
	}
	if len(reqs) > 0 {
		r.Details = append(r.Details, "console: "+QuotaConsoleURL(project))
	}
	if (exceeded > 0 || len(pinned) > 0) && r.Status == provider.Pass {
		r.Status = provider.Warn
	}
	switch r.Status {
	case provider.Fail:
		r.Reason = "one default job does not fit: " + strings.Join(fails, ", ")
	case provider.Warn:
		switch {
		case len(short) > 0:
			r.Reason = fmt.Sprintf("These quotas are full or too small for %d jobs at the same time: %s", peak, strings.Join(short, ", "))
		case exceeded > 0:
			r.Reason = fmt.Sprintf("Google refused %d VM starts in %s because a quota was full", exceeded, core.Short(rep.Since))
		default:
			r.Reason = fmt.Sprintf("jobs with region= waited for quota in %s in %s", strings.Join(sortedKeys(pinned), ", "), core.Short(rep.Since))
		}
	default:
		r.Reason = fmt.Sprintf("The quotas are large enough for %d jobs at the same time", peak)
	}
	r.Items = planItems(rep, reqs, project)
	if rep.HasGPULimit && rep.GPUsAllRegions == 0 {
		q := QuotaRequest{Key: QuotaKey{ID: "GPUS-ALL-REGIONS-per-project"}, Unit: unitGPU, Value: 4, PrefID: newPrefID(QuotaKey{ID: "GPUS-ALL-REGIONS-per-project"}),
			Justification: "JobVM self-hosted CI runners: GPU jobs (one VM per job)."}
		line := "INFO GPUS-ALL-REGIONS: limit 0: no gpu= job can start."
		d := rep.Present(quotaforecast.Snapshot{}, quotawire.Snapshot{}, now).Decide(q)
		if d.Print {
			line += " Only if you need GPU jobs: " + d.Request.Command(project, "")
		} else {
			line += " " + d.Note
		}
		r.Details = append(r.Details, line)
	}
	if exceeded > 0 && r.Status != provider.Pass && len(short) > 0 {
		r.Reason += fmt.Sprintf("; %d QUOTA_EXCEEDED in %s", exceeded, core.Short(rep.Since))
	}
	if n, k, ok := rep.DefaultJobsFit(); ok {
		r.Reason += fmt.Sprintf("; the current limits hold %d parallel default jobs (first limit: %s)", n, k)
	}
	switch {
	case len(reqs) > 0:
		r.Fix = fmt.Sprintf("jobvm quota request --project %s --region %s (shows the plan and asks first), or run the gcloud command of each \"ask for\" line", project, region)
	case r.Status == provider.Warn && exceeded == 0 && len(short) == 0 && len(pinned) > 0:
		r.Fix = "ask for more quota in the region of the label (jobvm quota plan), use a smaller shape, or remove region= so that overflow_regions can take the job"
	case r.Status != provider.Pass:
		r.Fix = quotaFix(rep, r.Status == provider.Fail, exceeded > 0)
	}
	return r
}

// quotaFix is the fix of a quota result with no new request to send. It
// names an open or a denied request only when the report has one.
func quotaFix(rep *QuotaReport, failed, exceeded bool) string {
	keys := map[QuotaKey]bool{}
	for _, l := range rep.Lines {
		keys[l.Key] = true
	}
	for _, e := range rep.Events {
		k := QuotaKey{ID: e.Quota, Region: e.Region}
		if e.Family != "" {
			k.DimName, k.DimValue = vmFamily, e.Family
		}
		keys[k] = true
	}
	var pending, denied, do []string
	for _, p := range rep.Prefs {
		switch {
		case !keys[p.Key()]:
		case p.State() == "pending":
			pending = append(pending, p.ID)
		case p.State() == "denied":
			denied = append(denied, p.ID)
		}
	}
	if len(pending) > 0 {
		do = append(do, waitFix(pending))
	}
	if failed {
		do = append(do, "use other families (default_families_x64, default_families_arm64 in main.tf)")
	} else {
		do = append(do, "lower max_vms in main.tf")
	}
	switch {
	case len(denied) > 0:
		do = append(do, "add another region (overflow_regions). Do not send the denied request again ("+strings.Join(denied, ", ")+")")
	case exceeded:
		do = append(do, "ask for more of the quota in the QUOTA_EXCEEDED lines")
	}
	fix := strings.Join(do, ", or ")
	if failed {
		return fix
	}
	return "If your jobs start in time, do nothing: JobVM tries other machines first. If not, " + fix
}

func grantedText(p QuotaPref) string {
	if !p.HasGranted {
		return "-"
	}
	return num(p.Granted)
}

// --- Cache --------------------------------------------------------------

func (c *Checker) cache(ctx context.Context) provider.Result {
	b := c.F.Get("JOBVM_CACHE_BUCKET", "")
	if b == "" {
		if c.F.Service == nil {
			return skip("controller env unknown")
		}
		return skip("cache is off (no JOBVM_CACHE_BUCKET)")
	}
	var bucket struct {
		Location  string `json:"location"`
		Lifecycle struct {
			Rule []struct {
				Action struct {
					Type string `json:"type"`
				} `json:"action"`
				Condition struct {
					Age                 *int     `json:"age"`
					DaysSinceCustomTime *int     `json:"daysSinceCustomTime"`
					MatchesPrefix       []string `json:"matchesPrefix"`
				} `json:"condition"`
			} `json:"rule"`
		} `json:"lifecycle"`
		IAMConfiguration struct {
			PublicAccessPrevention string `json:"publicAccessPrevention"`
		} `json:"iamConfiguration"`
	}
	if err := c.API.Get(ctx, storageAPI+"b/"+url.PathEscape(b), &bucket); err != nil {
		if IsNotFound(err) {
			return fail("terraform apply", "bucket %s not found", b)
		}
		return c.apiErr("get cache bucket", err)
	}
	ageDays, accessDays, uploads := 0, 0, false
	for _, rl := range bucket.Lifecycle.Rule {
		if rl.Action.Type == "Delete" && rl.Condition.DaysSinceCustomTime != nil && rl.Condition.Age == nil {
			// Expiry by last access (cache_expire_after_last_access_days).
			accessDays = *rl.Condition.DaysSinceCustomTime
			continue
		}
		if rl.Action.Type != "Delete" || rl.Condition.Age == nil {
			continue
		}
		if len(rl.Condition.MatchesPrefix) > 0 {
			for _, p := range rl.Condition.MatchesPrefix {
				if strings.Contains(p, "_uploads") {
					uploads = true
				}
			}
			continue
		}
		ageDays = *rl.Condition.Age
	}
	r := pass("bucket deletes entries after %dd, uploads after 1d", ageDays)
	if accessDays > 0 {
		r = pass("bucket deletes entries %dd after the last access, all after %dd, uploads after 1d", accessDays, ageDays)
	}
	r.Details = append(r.Details, "bucket "+b+" in "+strings.ToLower(bucket.Location))
	if c.F.Get("JOBVM_CACHE_KEYLESS", "") == "true" {
		r.Details = append(r.Details, "keyless mode: the runner service account has no bucket access; the controller signs the URLs")
	} else {
		r.Details = append(r.Details, "direct mode: the runner service account has bucket access (cache_keyless = false)")
	}
	if ageDays == 0 {
		r = warn("add a lifecycle Delete rule (cache_retention_days)", "bucket %s has no age rule; the cache grows without limit", b)
	} else if !uploads {
		r = warn("add a Delete rule (age 1) for the prefix actions-cache/_uploads/ with gcloud storage buckets update --lifecycle-file FILE, or run terraform apply", "no rule for unfinished uploads")
	}
	if bucket.IAMConfiguration.PublicAccessPrevention != "enforced" {
		r.Status = provider.Fail
		r.Reason = "public access prevention is not enforced on " + b
		r.Fix = "gcloud storage buckets update gs://" + b + " --public-access-prevention"
	}
	// The cache server bundle for each arch.
	if bun := c.F.Get("JOBVM_CACHE_BUNDLE", ""); bun != "" {
		for _, arch := range []string{"x64", "arm64"} {
			obj := strings.ReplaceAll(bun, "{arch}", arch)
			bk, name, ok := strings.Cut(strings.TrimPrefix(obj, "gs://"), "/")
			if !ok {
				continue
			}
			var o struct {
				Size    string    `json:"size"`
				Updated time.Time `json:"updated"`
			}
			err := c.API.Get(ctx, storageAPI+"b/"+url.PathEscape(bk)+"/o/"+url.PathEscape(name), &o)
			switch {
			case IsNotFound(err):
				r.Status = core.Worse(r.Status, provider.Warn)
				r.Details = append(r.Details, "bundle "+arch+": missing; jobs use the GitHub cache")
				if r.Fix == "" {
					r.Fix = c.bundleFix(ctx, "cache/build-bundle.sh out gs://"+bk+"/"+strings.TrimSuffix(name, "jobvm-cache-"+arch+".tar.gz"), "no cache")
				}
				if r.Status == provider.Warn && !strings.Contains(r.Reason, "bundle") {
					r.Reason = "cache bundle missing for " + arch
				}
			case err != nil:
				r.Details = append(r.Details, r.ReadErrors.Line("bundle "+arch+": "+err.Error()))
			default:
				r.Details = append(r.Details, fmt.Sprintf("bundle %s: %s bytes, %s old", arch, o.Size, core.Short(c.now().Sub(o.Updated))))
			}
		}
	}
	return r
}

// bundleFix returns the fix text for a missing bundle. With
// JOBVM_RELEASE_BASE_URL (Terraform release_base_url), the controller
// copies the bundles at start (bundlemirror.go), so the text tells that
// first and gives the manual upload as the fallback. Without it, the
// text is the upload command. lack is what a VM has in its first job
// when it starts before the copy ends, for example "no cache". A
// controller with no manifest pin does not copy (F-03 of
// the security review of 2026-11-27): the text is then the
// upload.
func (c *Checker) bundleFix(ctx context.Context, upload, lack string) string {
	base := c.F.Get("JOBVM_RELEASE_BASE_URL", "")
	if base == "" {
		return upload
	}
	if pin := c.readVersions(ctx).ManifestPin; pin != nil && !*pin {
		return "This controller has no manifest pin (a build without JOBVM_RELEASE_MANIFEST_SHA256), so it does not copy the bundles from " + base +
			". A release build has the pin. Upload the bundle: " + upload
	}
	return "The controller copies the bundles of its version from " + base +
		" at start. A VM that starts before the copy ends has " + lack +
		" in its first job. Wait some minutes and run doctor again. If the bundle stays missing (see the controller log), upload it: " + upload
}

// --- VMs ----------------------------------------------------------------

// Runner is one runner VM for "jobvm status".
type Runner struct {
	Name, Zone, Status, MachineType, Owner, Repo, Workflow, Kind string
	Spot                                                         bool
	Created                                                      time.Time
	Subnet                                                       string
	// Install is the install ID (label jobvm-install). A VM without the
	// label belongs to the default install "jobvm" (provider.InstallOf).
	Install string
	// Fleet, Preset, Pool and Job are VM labels; "" when the VM has none.
	// A warm pool VM keeps Pool after a job took it (Kind "runner").
	// Taken is the time of the take.
	Fleet, Preset, Pool, Job string
	Taken                    time.Time
}

// runnerFields are the fields of a VM list that ListRunners reads. Without
// this mask, each VM comes with its metadata: about 160 KB, compressed.
// The page token and the marks of an answer that is not complete stay.
const runnerFields = "nextPageToken,unreachables,warning,items/*/warning/code," +
	"items/*/instances(name,zone,status,creationTimestamp,machineType,labels,scheduling/provisioningModel,networkInterfaces/subnetwork)"

// ListRunners returns the JobVM VMs (labels jobvm=runner or jobvm=pool) in the region.
// silent has the zones of the region that gave no answer: the VMs there are
// not in the list, and nothing tells if they exist.
func ListRunners(ctx context.Context, api API, project, region string) (vms []Runner, silent []string, err error) {
	insts, silent, err := listInstanceFields(ctx, api, project, `labels.jobvm:*`, runnerFields)
	if err != nil {
		return nil, nil, err
	}
	var out []Runner
	for _, in := range insts {
		zone := lastPart(in.Zone)
		if region != "" && !strings.HasPrefix(zone, region+"-") {
			continue
		}
		kind := in.Labels["jobvm"]
		if kind != "runner" && kind != "pool" {
			continue
		}
		r := Runner{Name: in.Name, Zone: zone, Status: in.Status, MachineType: lastPart(in.MachineType),
			Owner: in.Labels["jobvm-owner"], Repo: in.Labels["jobvm-repo"], Workflow: in.Labels["jobvm-workflow"],
			Kind: kind, Spot: in.Scheduling.ProvisioningModel == "SPOT", Created: in.CreationTimestamp,
			Install: provider.InstallOf(in.Labels),
			Fleet:   in.Labels["jobvm-fleet"], Preset: in.Labels["jobvm-preset"], Pool: in.Labels["jobvm-pool"], Job: in.Labels[provider.LabelJob]}
		if n, err := strconv.ParseInt(in.Labels["jobvm-taken"], 10, 64); err == nil && n > 0 {
			r.Taken = time.Unix(n, 0)
		}
		if len(in.NetworkInterfaces) > 0 {
			r.Subnet = in.NetworkInterfaces[0].Subnetwork
		}
		out = append(out, r)
	}
	return out, inRegion(silent, region), nil
}

// noAnswer is the text for zones that gave no answer.
func noAnswer(silent []string) string {
	return "the list of the VMs is not complete: no answer from " + strings.Join(silent, ", ")
}

func (c *Checker) vms(ctx context.Context) provider.Result {
	all, silent, err := ListRunners(ctx, c.API, c.F.Project, c.F.Region)
	if err != nil {
		return c.apiErr("list instances", err)
	}
	maxRun := time.Duration(c.F.IntParam("max-hours", 6)) * time.Hour
	sub := c.subnetPath()
	now := c.now()
	var mine []Runner
	others, pools := 0, 0
	install := provider.InstallID(c.F.Name)
	for _, v := range all {
		if v.Install != install {
			continue // another install in the project (gcp.installs)
		}
		if v.Kind == "pool" {
			pools++
			continue
		}
		if v.Subnet != "" && !sameLink(v.Subnet, sub) {
			others++
			continue
		}
		mine = append(mine, v)
	}
	r := pass("%d runner VMs, none orphaned", len(mine))
	if others > 0 || pools > 0 {
		r.Details = append(r.Details, fmt.Sprintf("not counted: %d runners in other subnets, %d pool VMs", others, pools))
	}
	off, old := 0, 0
	for _, v := range mine {
		age := now.Sub(v.Created)
		switch {
		case age > maxRun+time.Hour:
			old++
			r.Details = append(r.Details, fmt.Sprintf("%s: %s, %s old (limit %s)", v.Name, v.Status, core.Short(age), core.Short(maxRun)))
		case (v.Status == "TERMINATED" || v.Status == "STOPPED" || v.Status == "SUSPENDED") && age > 20*time.Minute:
			off++
			r.Details = append(r.Details, fmt.Sprintf("%s: powered off, %s old", v.Name, core.Short(age)))
		}
	}
	switch {
	case old > 0:
		r.Status = provider.Fail
		r.Reason = fmt.Sprintf("%d VMs are older than max-hours; maxRunDuration did not delete them", old)
		r.Fix = "delete each VM that the details name (gcloud compute instances delete VM --zone ZONE --project " + c.F.Project + "), then check gcp.janitor: it deletes old VMs"
	case off > 0:
		r.Status = provider.Warn
		r.Reason = fmt.Sprintf("%d powered-off VMs stay (they cost disk)", off)
		r.Fix = "check the janitor (gcp.janitor); it deletes them every 10m"
	}
	if len(silent) > 0 {
		if r.Status == provider.Pass {
			r.Status = provider.Warn
			r.Reason = fmt.Sprintf("%d runner VMs in the other zones, none orphaned; %s", len(mine), noAnswer(silent))
			r.Fix = "the VMs in these zones are not known; run `jobvm doctor` again when the zones answer"
		} else {
			r.Details = append(r.Details, r.ReadErrors.Line(noAnswer(silent)))
		}
	}
	return r
}

// --- Janitor ------------------------------------------------------------

func (c *Checker) janitor(ctx context.Context) provider.Result {
	name := c.F.Name + "-janitor"
	var job struct {
		State           string    `json:"state"`
		Schedule        string    `json:"schedule"`
		LastAttemptTime time.Time `json:"lastAttemptTime"`
		Status          *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"status"`
		HTTPTarget struct {
			URI string `json:"uri"`
		} `json:"httpTarget"`
	}
	err := c.API.Get(ctx, fmt.Sprintf("%sprojects/%s/locations/%s/jobs/%s", schedulerAPI, c.F.Project, c.F.Region, name), &job)
	if err != nil {
		if IsNotFound(err) {
			return fail("terraform apply", "scheduler job %s not found; nothing deletes stale VMs", name)
		}
		return c.apiErr("get scheduler job", err)
	}
	if job.State != "ENABLED" {
		return fail("gcloud scheduler jobs resume "+name+" --location "+c.F.Region, "%s is %s", name, job.State)
	}
	if job.LastAttemptTime.IsZero() {
		return warn("wait 10 minutes, then run jobvm doctor again", "%s has not run yet", name)
	}
	ago := c.now().Sub(job.LastAttemptTime)
	r := pass("%s ran %s ago, OK", name, core.Short(ago))
	r.Details = []string{"schedule " + job.Schedule}
	if job.Status != nil && job.Status.Code != 0 {
		r = fail("run gcloud run services logs read NAME-controller --project PROJECT --region REGION and look for /tasks/janitor",
			"last run failed: %s %s", rpcCode(job.Status.Code), core.Trunc(job.Status.Message, 60))
	} else if ago > 30*time.Minute {
		r = warn("run gcloud scheduler jobs describe "+name+" --location REGION --project PROJECT; check that the job is ENABLED", "%s last ran %s ago", name, core.Short(ago))
	}
	if u := c.F.TasksURL(); u != "" && job.HTTPTarget.URI != "" {
		ok := false
		// With tasks_service, the janitor calls the tasks service
		// (JOBVM_TASKS_URL); the controller URLs stay valid.
		for _, base := range append(c.F.URLs(), u) {
			if strings.TrimRight(base, "/")+"/tasks/janitor" == job.HTTPTarget.URI {
				ok = true
			}
		}
		if !ok {
			r.Status = provider.Fail
			r.Reason = "janitor calls " + job.HTTPTarget.URI
			r.Fix = "point it to " + u + "/tasks/janitor"
		}
	}
	return r
}

// rpcCode names a google.rpc.Code.
func rpcCode(c int) string {
	names := map[int]string{1: "CANCELLED", 2: "UNKNOWN", 3: "INVALID_ARGUMENT", 4: "DEADLINE_EXCEEDED",
		5: "NOT_FOUND (HTTP 404)", 7: "PERMISSION_DENIED (HTTP 403)", 8: "RESOURCE_EXHAUSTED", 13: "INTERNAL (HTTP 5xx)",
		14: "UNAVAILABLE (HTTP 503)", 16: "UNAUTHENTICATED (HTTP 401)"}
	if n, ok := names[c]; ok {
		return n
	}
	return fmt.Sprintf("code %d", c)
}

// --- Logs ---------------------------------------------------------------

// LogEntry is one Cloud Logging entry.
type LogEntry struct {
	InsertID    string         `json:"insertId"`
	Timestamp   time.Time      `json:"timestamp"`
	Severity    string         `json:"severity"`
	TextPayload string         `json:"textPayload"`
	JSONPayload map[string]any `json:"jsonPayload"`
	HTTPRequest *struct {
		Status     int    `json:"status"`
		RequestURL string `json:"requestUrl"`
	} `json:"httpRequest"`
	LogName  string `json:"logName"`
	Resource struct {
		Labels struct {
			ServiceName string `json:"service_name"` // the Cloud Run service
		} `json:"labels"`
	} `json:"resource"`
	// ReceiveTime is the time of Cloud Logging; the writer cannot set it.
	ReceiveTime time.Time `json:"receiveTimestamp"`
	origin      string    // events.OriginField, which ReadLogs removes from JSONPayload
}

// Text returns the message of an entry.
func (e LogEntry) Text() string {
	if e.TextPayload != "" {
		return e.TextPayload
	}
	if m, ok := e.JSONPayload["message"].(string); ok {
		if er, ok := e.JSONPayload["err"].(string); ok && er != "" {
			return m + ": " + er
		}
		return m
	}
	if e.HTTPRequest != nil {
		u, _ := url.Parse(e.HTTPRequest.RequestURL)
		p := e.HTTPRequest.RequestURL
		if u != nil {
			p = u.Path
		}
		return fmt.Sprintf("HTTP %d %s", e.HTTPRequest.Status, p)
	}
	return ""
}

// logKey identifies an entry: Cloud Logging takes two entries with the
// same log name, time and insert ID as one entry.
type logKey struct {
	log, id string
	at      int64
}

// listBody is the body of one entries:list call.
func listBody(project, filter, tok string, size int) map[string]any {
	b := map[string]any{
		"resourceNames": []string{"projects/" + project},
		"filter":        filter,
		"orderBy":       "timestamp desc",
		"pageSize":      size,
	}
	if tok != "" {
		b["pageToken"] = tok
	}
	return b
}

// ReadLogs lists entries that match filter, newest first (at most max).
func ReadLogs(ctx context.Context, api API, project, filter string, max int) ([]LogEntry, error) {
	var all []LogEntry
	err := ReadLogsEach(ctx, api, project, filter, max, 1000, func(es []LogEntry) error {
		all = append(all, es...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// ReadLogsEach lists entries that match filter, newest first (at most
// max), one page of at most pageSize entries at a time (1 to 1000). It
// calls fn for each page and keeps no page: the memory holds one page.
// An error of fn stops the read.
//
// Cloud Logging gives the last entry of a full page again as the first
// entry of the next page (measured on 2026-12-22, for each page size and
// both orders). fn gets each entry one time: else each report counts one
// more line for each page, also the cost total. So a page after the first
// one asks for one entry more.
func ReadLogsEach(ctx context.Context, api API, project, filter string, limit, pageSize int, fn func([]LogEntry) error) error {
	return readLogsOrder(ctx, api, project, filter, "timestamp desc", limit, pageSize, fn)
}

// maxLogPages is the most pages of one log read. The number of lines is
// the usual limit; a page can be empty and have a next page.
const maxLogPages = 2000

// readLogsOrder is ReadLogsEach with an order: "timestamp desc" or
// "timestamp asc".
func readLogsOrder(ctx context.Context, api API, project, filter, order string, limit, pageSize int, fn func([]LogEntry) error) error {
	ctx = core.WithQuotaWait(ctx, nil) // the limit of the caller, or one for this read
	ctx, lines := progress.Reading(ctx, "reads log lines")
	pageSize = min(max(pageSize, 1), 1000)
	tok := ""
	var before map[logKey]bool // the entries of the page before
	list := pages.Guard{Most: maxLogPages}
	for n := 0; n < limit; {
		size := min(pageSize, limit-n)
		if tok != "" {
			size = min(size+1, 1000)
		}
		var out struct {
			Entries []LogEntry `json:"entries"`
			Next    string     `json:"nextPageToken"`
		}
		body := listBody(project, filter, tok, size)
		body["orderBy"] = order
		if err := postLogs(ctx, api, body, &out); err != nil {
			return err
		}
		page := make(map[logKey]bool, len(out.Entries))
		out.Entries = slices.DeleteFunc(out.Entries, func(e LogEntry) bool {
			k := logKey{log: e.LogName, id: e.InsertID, at: e.Timestamp.UnixNano()}
			page[k] = true
			return e.InsertID != "" && before[k]
		})
		before = page
		if len(out.Entries) > limit-n {
			out.Entries = out.Entries[:limit-n]
		}
		for i, e := range out.Entries {
			out.Entries[i].origin, _ = e.JSONPayload[events.OriginField].(string)
			delete(e.JSONPayload, events.OriginField) // no report or archive shows it
		}
		n += len(out.Entries)
		lines.Add(len(out.Entries))
		if err := fn(out.Entries); err != nil {
			return err
		}
		if n >= limit {
			break
		}
		if err := list.Next(out.Next); err != nil {
			return fmt.Errorf("read the log: %w", err)
		}
		if tok = out.Next; tok == "" {
			break
		}
	}
	return nil
}

// errorKey groups messages that differ only in IDs and numbers.
func errorKey(s string) string {
	// A Google API error holds the useful text in its last message:"...".
	if i := strings.LastIndex(s, `message:"`); i >= 0 {
		head, _, _ := strings.Cut(s, ": googleapi")
		inner, _, _ := strings.Cut(s[i+9:], `"`)
		s = head + ": " + inner
	}
	s = core.Trunc(s, 200)
	// Replace long numbers (job IDs, run IDs) so that the messages group.
	var b strings.Builder
	run := ""
	flush := func() {
		if len(run) >= 4 {
			b.WriteString("N")
		} else {
			b.WriteString(run)
		}
		run = ""
	}
	for _, r := range s {
		if r >= '0' && r <= '9' {
			run += string(r)
			continue
		}
		flush()
		b.WriteRune(r)
	}
	flush()
	return core.Trunc(b.String(), 90)
}

// errorsFilter is the Cloud Logging filter of gcp.errors: the log lines
// of the controller service since the time since. It reads no Cloud
// Audit Logs entry (resource.type gce_instance). Thus the expected ERROR
// entries of GCE for the cancel of a hedge insert by a delete
// (OPERATION_CANCELED_BY_USER, code 6) do not count.
func errorsFilter(service string, since time.Time) string {
	return fmt.Sprintf(`resource.type="cloud_run_revision" AND resource.labels.service_name=%q AND severity>=WARNING AND timestamp>=%q`,
		service, since.UTC().Format(time.RFC3339))
}

// cacheFault is the message of the controller for a failed cache request
// (internal/cachesign). It is a WARNING for a temporary fault of the object store.
const cacheFault = "cache sign: error"

func isCacheFault(e LogEntry) bool { return e.JSONPayload["message"] == cacheFault }

// lasting tells if 5 of 10 minutes in sequence have a fault. A quiet install does
// not have a request each minute. Single faults with more time between them are not
// one fault that lasts.
func lasting(minutes []int64) bool {
	slices.Sort(minutes)
	for i := 4; i < len(minutes); i++ {
		if minutes[i]-minutes[i-4] < 10 {
			return true
		}
	}
	return false
}

func (c *Checker) errors(ctx context.Context) provider.Result {
	now := c.now()
	filter := errorsFilter(c.F.ServiceName(), now.Add(-24*time.Hour))
	const most = 3000
	es, err := ReadLogs(ctx, c.API, c.F.Project, filter, most)
	least := "" // a limit cut the count of the warnings
	if err == nil && len(es) >= most {
		// Many warnings must not hide an older error: read the errors alone.
		least = "at least "
		es = slices.DeleteFunc(es, func(e LogEntry) bool { return e.Severity != "WARNING" })
		// Also the cache faults, which can be warnings.
		es = slices.DeleteFunc(es, isCacheFault)
		for _, sev := range []string{"severity>=ERROR", `severity=WARNING AND jsonPayload.message="` + cacheFault + `"`} {
			var more []LogEntry
			if more, err = ReadLogs(ctx, c.API, c.F.Project, strings.Replace(filter, "severity>=WARNING", sev, 1), most); err != nil {
				break
			}
			es = append(more, es...)
		}
	}
	if err != nil {
		return c.apiErr("read logs", err)
	}
	type agg struct {
		n, hour int
		sev     string
	}
	by := map[string]*agg{}
	errDay, errHour, warnDay := 0, 0, 0
	// The minutes with a cache fault. A fault gives many lines in a minute, so a
	// minute counts one time: as an error when it has an ERROR line, else as a fault.
	faults, withError, hourFaults := map[int64]bool{}, map[int64]bool{}, []int64{}
	for _, e := range es {
		isErr := e.Severity == "ERROR" || e.Severity == "CRITICAL" || e.Severity == "ALERT" || e.Severity == "EMERGENCY"
		inHour := now.Sub(e.Timestamp) <= time.Hour
		if m := e.Timestamp.Unix() / 60; isCacheFault(e) {
			if inHour && !slices.Contains(hourFaults, m) {
				hourFaults = append(hourFaults, m)
			}
			faults[m] = true
			withError[m] = withError[m] || isErr
		}
		if isErr {
			errDay++
			if inHour {
				errHour++
			}
		} else {
			warnDay++
		}
		sev := e.Severity + "?"
		k := sev[:1] + " " + errorKey(e.Text())
		a := by[k]
		if a == nil {
			a = &agg{sev: e.Severity}
			by[k] = a
		}
		a.n++
		if inHour {
			a.hour++
		}
	}
	faultDay := 0
	for m := range faults {
		if !withError[m] {
			faultDay++
		}
	}
	text := ""
	if faultDay > 0 {
		text = fmt.Sprintf("temporary cache faults in %d min of 24h, ", faultDay)
	}
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return by[keys[i]].n > by[keys[j]].n })
	r := pass("no errors in 24h (%s%d warnings)", least, warnDay)
	for i, k := range keys {
		if i == 6 {
			r.Details = append(r.Details, fmt.Sprintf("... %d more kinds", len(keys)-6))
			break
		}
		r.Details = append(r.Details, fmt.Sprintf("%dx (1h: %d) %s", by[k].n, by[k].hour, k))
	}
	switch {
	case errHour >= 5 || lasting(hourFaults):
		r.Status = provider.Fail
		r.Reason = fmt.Sprintf("%d errors in 1h, %d in 24h, %s%s%d warnings", errHour, errDay, text, least, warnDay)
		r.Fix = "read the messages of this check (jobvm doctor -v), and the Cloud Run service " + c.F.ServiceName() + " in Cloud Logging. For one job: jobvm logs --project " + c.F.Project + " JOB_ID"
	case errDay > 0 || faultDay > 0:
		r.Status = provider.Warn
		r.Reason = fmt.Sprintf("%d errors in 24h (%d in 1h), %s%s%d warnings", errDay, errHour, text, least, warnDay)
		r.Fix = "read the messages of this check (jobvm doctor -v). For one job: jobvm logs --project " + c.F.Project + " JOB_ID"
	}
	return r
}

// --- Terraform ----------------------------------------------------------

func (c *Checker) terraform(ctx context.Context) provider.Result {
	f := c.F
	if f.TFRemote != "" {
		// The doctor does not run terraform: it reads only a local state.
		r := skip("remote state (backend %s): the doctor reads only local state", f.TFRemote)
		r.Fix = "to see the outputs, run: terraform -chdir=" + core.ShellQuote(f.TFDir) + " output (or tofu)"
		return r
	}
	if f.TFErr != nil {
		return warn("pass the folder that holds terraform.tfstate", "state: %v", f.TFErr)
	}
	r := pass("%d outputs match the live install", len(f.TFOutputs))
	if f.TFLocked {
		r.Status = provider.Warn
		r.Details = append(r.Details, "state is locked: a terraform run is active or crashed")
		r.Fix = "wait for the run; if it crashed, terraform force-unlock"
	}
	cmp := func(out, live string) {
		v, ok := f.TFOutputs[out]
		if !ok || live == "" {
			return
		}
		if v != live {
			r.Status = provider.Fail
			r.Details = append(r.Details, fmt.Sprintf("%s: state %s, live %s", out, v, live))
			r.Fix = "terraform plan shows the drift; apply or fix the name"
		}
	}
	if f.Service != nil {
		cmp("webhook_url", strings.TrimRight(f.Service.URI, "/")+"/webhook")
		cmp("controller_service_account", f.Service.Template.ServiceAccount)
	} else if _, ok := f.TFOutputs["webhook_url"]; ok {
		r.Status = provider.Fail
		r.Details = append(r.Details, "state has webhook_url, but the service is missing")
		r.Fix = "terraform apply"
	}
	cmp("cache_bucket", f.Env["JOBVM_CACHE_BUCKET"])
	cmp("runner_service_account", f.Env["JOBVM_RUNNER_SA"])
	cmp("gitlab_runner_service_account", f.Env["JOBVM_GITLAB_RUNNER_SA"])
	if u := f.ConsoleIAPURL(); u != "" {
		cmp("console_url", u+"/console")
	}
	switch r.Status {
	case provider.Fail:
		r.Reason = "Terraform state and the live install differ"
	case provider.Warn:
		r.Reason = "Terraform state is locked"
	}
	return r
}

// --- Serial console -----------------------------------------------------

// SerialOutput returns the serial port 1 output of a VM.
func SerialOutput(ctx context.Context, api API, project, zone, name string) (string, error) {
	var out struct {
		Contents string `json:"contents"`
	}
	err := api.Get(ctx, fmt.Sprintf("%sprojects/%s/zones/%s/instances/%s/serialPort?port=1", computeAPI, project, zone, name), &out)
	return out.Contents, err
}

// IsNotReady tells if err is the answer of Compute Engine for a VM that it
// still makes: such a VM is in the list, and it has no serial console.
func IsNotReady(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Code == 400 && strings.Contains(he.Msg, "is not ready")
}

// FindVM returns the zone of a VM in the region, or "" when it is gone. A
// VM that can be in a zone with no answer is an error.
func FindVM(ctx context.Context, api API, project, region, name string) (string, error) {
	insts, silent, err := listInstances(ctx, api, project, fmt.Sprintf("name = %q", name))
	if err != nil {
		return "", err
	}
	for _, in := range insts {
		if in.Name == name && (region == "" || strings.HasPrefix(lastPart(in.Zone), region+"-")) {
			return lastPart(in.Zone), nil
		}
	}
	if silent = inRegion(silent, region); len(silent) > 0 {
		return "", &provider.SilentZonesError{Zones: silent}
	}
	return "", nil
}

// splitList reads a comma-separated list. Empty gives nil.
func splitList(v string) []string {
	var out []string
	for _, x := range strings.Split(v, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}
