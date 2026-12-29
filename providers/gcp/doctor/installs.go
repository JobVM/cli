// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.installs: other JobVM installs in the same project.
//
// Several installs can share a project when each has its own Terraform
// name (the install ID, label jobvm-install). Two installs with the same
// env take the same jobs when their GitHub Apps see the same
// repositories: both make a VM for each job. Each install also uses the
// same CPU quota of the project.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/reqwork"
	"github.com/jobvm/cli/provider"
)

// defaultEnv is the env of a controller without JOBVM_ENV (server.DefaultEnv).
const defaultEnv = "production"

// envName returns the env of a controller: the JOBVM_ENV value or defaultEnv.
func envName(v string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return defaultEnv
}

// listServices returns the Cloud Run services of a region.
func listServices(ctx context.Context, api API, project, region string) ([]Service, error) {
	var all []Service
	err := pages.Each(20, func(tok string) (string, error) {
		var out struct {
			Services []Service `json:"services"`
			Next     string    `json:"nextPageToken"`
		}
		u := fmt.Sprintf("%sprojects/%s/locations/%s/services", runAPI, project, region)
		if tok != "" {
			u += "?pageToken=" + url.QueryEscape(tok)
		}
		if err := api.Get(ctx, u, &out); err != nil {
			return "", err
		}
		all = append(all, out.Services...)
		return out.Next, nil
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// plainEnv returns a plain env value of the first container. It never
// reads a value from Secret Manager.
func (s Service) plainEnv(k string) (string, bool) {
	if len(s.Template.Containers) == 0 {
		return "", false
	}
	for _, e := range s.Template.Containers[0].Env {
		if e.Name == k && e.ValueSource == nil {
			return e.Value, true
		}
	}
	return "", false
}

// controllerInstall returns the install ID of a JobVM controller service.
// ok is false for other services (also for the scale set listener).
func controllerInstall(s Service) (id string, ok bool) {
	name := lastPart(s.Name)
	_, hasProject := s.plainEnv("JOBVM_PROJECT")
	switch {
	case s.Labels["jobvm"] == "controller":
	case s.Labels["jobvm"] == "" && hasProject && strings.HasSuffix(name, "-controller"):
		// An older install: no labels on the service.
	default:
		return "", false
	}
	if v := s.Labels[provider.LabelInstall]; v != "" {
		return v, true
	}
	if v, _ := s.plainEnv("JOBVM_INSTALL"); v != "" {
		return provider.InstallID(v), true
	}
	return provider.InstallID(strings.TrimSuffix(name, "-controller")), true
}

// otherInstall is an install that the check found.
type otherInstall struct {
	id      string
	service string   // the Cloud Run service; empty when only VMs were found
	region  string   // the region of the service; empty: the region of the scan
	env     string   // the controller env; empty when not known
	vmEnvs  []string // jobvm-env labels of its labeled VMs
	vms     int
}

// envRe is the rule of an env name: the label part env=NAME
// (internal/labels, parseName) accepts the same names.
var envRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// envMaxLen is the length limit of an env name (internal/labels).
const envMaxLen = 32

// CheckEnvName checks an env name for "jobvm init --env". Empty is the
// default env.
func CheckEnvName(env string) error {
	if env == "" {
		return nil
	}
	if len(env) > envMaxLen || !envRe.MatchString(env) {
		return fmt.Errorf("--env %q: want 1 to %d lower case letters, digits and - (not first or last), as in the label part env=NAME", env, envMaxLen)
	}
	return nil
}

// installScan is what scanInstalls found in a project.
type installScan struct {
	others map[string]*otherInstall
	// selfEnv is the env of the controller service of the install
	// itself; empty when that service was not found.
	selfEnv string
	notes   []string
	// silent are the zones that gave no answer: an install that has only
	// VMs there is not in others.
	silent []string
	// short tells which list has more entries than the scan read; empty:
	// none.
	short string
	// listed counts the lists that the scan could read (0 to 2).
	listed int
	// off counts the lists of an API that is off (0 to 2). With the API
	// off, the project has none of its resources, so no install.
	off int
}

// scanInstalls lists the other JobVM installs of a project: the
// controller services in the region and the labeled VMs in all zones.
// own is the install ID and ownService the controller service of the
// install itself. A 403 is a note. With lenient, a 404 is a note too
// (a new project before terraform apply).
func scanInstalls(ctx context.Context, api API, project, region, own, ownService string, lenient bool) (*installScan, error) {
	sc := &installScan{others: map[string]*otherInstall{}}
	get := func(id string) *otherInstall {
		if sc.others[id] == nil {
			sc.others[id] = &otherInstall{id: id}
		}
		return sc.others[id]
	}
	soft := func(err error) bool { return IsDenied(err) || (lenient && IsNotFound(err)) }
	svcs, err := listServices(ctx, api, project, region)
	switch {
	case soft(err) && apiOff(err):
		sc.off++
		sc.notes = append(sc.notes, "Cloud Run services: the Cloud Run Admin API is off, so the project has no controller service")
	case soft(err):
		sc.notes = append(sc.notes, "Cloud Run services: no permission to list (run.services.list) or the API is off")
	case err != nil:
		return nil, fmt.Errorf("list Cloud Run services: %w", err)
	default:
		sc.listed++
	}
	for _, s := range svcs {
		id, ok := controllerInstall(s)
		if !ok {
			continue
		}
		v, _ := s.plainEnv("JOBVM_ENV")
		if id == own || lastPart(s.Name) == ownService {
			sc.selfEnv = envName(v)
			continue
		}
		o := get(id)
		o.service = lastPart(s.Name)
		o.env = envName(v)
	}
	insts, silent, err := listInstances(ctx, api, project, `labels.jobvm:*`)
	switch {
	case soft(err) && apiOff(err):
		sc.off++
		sc.notes = append(sc.notes, "VMs: the Compute Engine API is off, so the project has no VM")
	case soft(err):
		sc.notes = append(sc.notes, "VMs: no permission to list (compute.instances.list) or the API is off")
	case err != nil:
		return nil, fmt.Errorf("list instances: %w", err)
	default:
		sc.listed++
		if len(silent) > 0 {
			sc.silent = silent
			sc.notes = append(sc.notes, "VMs: "+noAnswer(silent))
		}
	}
	for _, in := range insts {
		id := provider.InstallOf(in.Labels)
		if k := in.Labels["jobvm"]; id == own || (k != "runner" && k != "pool") {
			continue
		}
		o := get(id)
		o.vms++
		// A VM without the install label tells nothing sure about its
		// install (the upgrade rule): its env is not evidence.
		if e := in.Labels["jobvm-env"]; e != "" && in.Labels[provider.LabelInstall] != "" && !slices.Contains(o.vmEnvs, e) {
			o.vmEnvs = append(o.vmEnvs, e)
		}
	}
	return sc, nil
}

// verdict compares the other installs with the env of this
// install. sameFix is the fix when another install has the same env.
func (sc *installScan) verdict(project, region, own, ownEnv, sameFix string) provider.Result {
	if len(sc.others) == 0 && len(sc.silent) > 0 {
		r := warn("run `jobvm doctor` again when the zones answer",
			"no other JobVM install found in project %s, but %s (this install: %s, env %s)", project, noAnswer(sc.silent), own, ownEnv)
		r.Details = sc.notes
		return r
	}
	if len(sc.others) == 0 {
		r := pass("no other JobVM install in project %s (this install: %s, env %s)", project, own, ownEnv)
		r.Details = sc.notes
		return r
	}
	ids := make([]string, 0, len(sc.others))
	for id := range sc.others {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var same, maybe, details []string
	for _, id := range ids {
		o := sc.others[id]
		where := fmt.Sprintf("%d VMs", o.vms)
		if o.service != "" {
			in := region
			if o.region != "" {
				in = o.region
			}
			where = fmt.Sprintf("Cloud Run service %s in %s, %d VMs", o.service, in, o.vms)
		}
		env := o.env
		if env == "" {
			env = "not known"
			if len(o.vmEnvs) > 0 {
				env = "VMs have env " + strings.Join(o.vmEnvs, ",")
			}
		}
		details = append(details, fmt.Sprintf("install %s: %s; env: %s", id, where, env))
		switch {
		case o.env == ownEnv:
			same = append(same, id)
		case o.env == "" && slices.Contains(o.vmEnvs, ownEnv):
			maybe = append(maybe, id)
		}
	}
	details = append(details, sc.notes...)
	var r provider.Result
	switch {
	case len(same) > 0:
		r = fail(sameFix,
			"install %s has the same env %q as this install (%s): when their GitHub Apps see the same repositories, both make a VM for each job",
			strings.Join(same, ", "), ownEnv, own)
	case len(maybe) > 0:
		r = warn("if that install still runs, give it another env: set the Terraform variable env and run terraform apply",
			"VMs of install %s have the env %q of this install (%s); its controller was not found in %s",
			strings.Join(maybe, ", "), ownEnv, own, region)
	default:
		n := fmt.Sprintf("%d other JobVM installs in project %s; each has", len(ids), project)
		if len(ids) == 1 {
			n = fmt.Sprintf("1 other JobVM install in project %s; it has", project)
		}
		r = warn("the installs share the CPU, instance and IP quotas of the project; check gcp.quota for each install, or ask for a larger quota",
			"%s its own env, but they share the quotas", n)
	}
	r.Details = details
	if len(sc.silent) > 0 {
		r.ReadErrors.Line("VMs: " + noAnswer(sc.silent)) // the text output shows the line
	}
	return r
}

func (c *Checker) installs(ctx context.Context) provider.Result {
	own := provider.InstallID(c.F.Name)
	ownEnv := envName(c.F.Env["JOBVM_ENV"])
	sc, err := scanInstalls(ctx, c.API, c.F.Project, c.F.Region, own, c.F.ServiceName(), false)
	if err != nil {
		return fail("grant roles/run.viewer and roles/compute.viewer to the account that runs the doctor; then run jobvm doctor --stage deployed", "%v", err)
	}
	return sc.verdict(c.F.Project, c.F.Region, own, ownEnv,
		"give each install its own env (Terraform variable env), and use the label part env=NAME in the workflows of the other install; see "+docsurl.URL("docs/several-installs.md"))
}

// installsPre is pre.gcp.installs: before terraform apply, it refuses a
// planned install whose env another install of the project has. The
// planned env is the param "env" (jobvm init --env, jobvm doctor --env).
func (p *Preflight) installsPre(ctx context.Context) provider.Result {
	own := provider.InstallID(p.Name)
	planned := strings.ToLower(strings.TrimSpace(p.Params["env"]))
	if err := CheckEnvName(planned); err != nil {
		return fail("use a valid env name in --env NAME of jobvm install or jobvm init (Terraform variable env)", "%v", err)
	}
	ownEnv := envName(planned)
	sc, err := scanInstalls(ctx, p.API, p.Project, p.Region, own, p.Name+"-controller", true)
	if err != nil {
		return warn("run jobvm doctor --stage preflight again; it reads the Cloud Run services and the VMs of the project", "%v", err)
	}
	if sc.listed == 0 && sc.off == 2 {
		r := pass("the Cloud Run and Compute Engine APIs are off in project %s, so it has no JobVM install (this install: %s, env %s)", p.Project, own, ownEnv)
		r.Details = sc.notes
		return r
	}
	if sc.listed == 0 {
		r := skip("could not list the Cloud Run services and the VMs of project %s", p.Project)
		r.Details = sc.notes
		return r
	}
	unknown := sc.otherRegions(ctx, p.API, p.Project, own)
	r := sc.verdict(p.Project, p.Region, own, ownEnv,
		"give this install its own env: --env NAME of jobvm install or jobvm init (Terraform variable env), and use the label part env=NAME in its workflows; see "+docsurl.URL("docs/several-installs.md"))
	if sc.selfEnv != "" && sc.selfEnv != ownEnv && r.Status != provider.Fail {
		w := warn("if this is a second install, use another --name with jobvm init; to change the env of this install, keep the Terraform variable env",
			"install %s exists with env %q; the plan has env %q", own, sc.selfEnv, ownEnv)
		w.Details = r.Details
		return w
	}
	if id := sc.prefixOf(own); id != "" && sc.selfEnv == "" && r.Status != provider.Fail {
		w := warn("give jobvm install another --name that does not start with the name of the other install and \"-\", for example --name ci-test; do not change the name after the apply",
			"the names %s and %s have a common start: by default, the IAM rule of the controller with the shorter name also matches the VMs of the other install", id, own)
		w.Details = append(r.Details, r.Reason)
		return w
	}
	if sc.short != "" && len(unknown) == 0 && r.Status == provider.Pass {
		w := warn("make sure that no other JobVM install of the project has the env "+ownEnv, "no other JobVM install found in project %s, but not all service accounts are read", p.Project)
		w.Details = append(r.Details, r.ReadErrors.Line(sc.short))
		return w
	}
	if len(unknown) > 0 && r.Status != provider.Fail {
		ids := strings.Join(unknown, ", ")
		w := warn("make sure that the env of that install is not "+ownEnv+": read env in its main.tf, or give this install another --env",
			"the env of install %s is not known: the project has its service account, and its controller was not found in any region", ids)
		w.Details = append(r.Details, r.Reason)
		return w
	}
	return r
}

// otherRegions adds the installs of the other regions. The list of the
// service accounts is one call for all regions; only when it names an
// install that the scan did not find, the Cloud Run services of all
// regions are read. The result is the installs whose controller was not
// found.
func (sc *installScan) otherRegions(ctx context.Context, api API, project, own string) (unknown []string) {
	ids, err := installAccounts(ctx, api, project)
	switch {
	case errors.Is(err, pages.ErrIncomplete):
		sc.short = "installs in other regions: not all service accounts of the project are read: " + err.Error()
		sc.notes = append(sc.notes, sc.short)
	case err != nil:
		sc.notes = append(sc.notes, "installs in other regions: not checked, cannot list the service accounts (iam.serviceAccounts.list)")
		return nil
	}
	for _, id := range ids {
		if o := sc.others[id]; id != own && (o == nil || o.service == "") {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	svcs, _, err := ListAllServices(ctx, api, project)
	if err != nil {
		sc.notes = append(sc.notes, "installs in other regions: cannot list the Cloud Run services of all regions")
		return unknown
	}
	for _, s := range svcs {
		id, ok := controllerInstall(s.Service)
		if s.Kind != "service" || !ok || !slices.Contains(unknown, id) {
			continue
		}
		o := sc.others[id]
		if o == nil {
			o = &otherInstall{id: id}
			sc.others[id] = o
		}
		v, _ := s.plainEnv("JOBVM_ENV")
		o.service, o.region, o.env = lastPart(s.Name), s.Region, envName(v)
		unknown = slices.DeleteFunc(unknown, func(u string) bool { return u == id })
	}
	return unknown
}

// installAccounts returns the install IDs of the controller service
// accounts of a project (terraform/main.tf: NAME-controller, "JobVM
// controller"). With an error, it returns the IDs that it read.
func installAccounts(ctx context.Context, api API, project string) ([]string, error) {
	var ids []string
	err := pages.Each(20, func(tok string) (string, error) {
		var out struct {
			Accounts []struct {
				Email       string `json:"email"`
				DisplayName string `json:"displayName"`
			} `json:"accounts"`
			Next string `json:"nextPageToken"`
		}
		u := iamAPI + "projects/" + project + "/serviceAccounts?pageSize=100"
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		if err := api.Get(ctx, u, &out); err != nil {
			return "", err
		}
		for _, a := range out.Accounts {
			account, _, _ := strings.Cut(a.Email, "@")
			if name, ok := strings.CutSuffix(account, "-controller"); ok && a.DisplayName == "JobVM controller" {
				ids = append(ids, provider.InstallID(name))
			}
		}
		return out.Next, nil
	})
	return ids, err
}

// prefixOf returns another install whose name starts with own and "-", or
// the other way round. The name condition of narrow_compute_iam then
// matches the resources of both. "": none.
func (sc *installScan) prefixOf(own string) string {
	var ids []string
	for id := range sc.others {
		if strings.HasPrefix(id, own+"-") || strings.HasPrefix(own, id+"-") {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return strings.Join(ids, ", ")
}

// runLocationsAPI lists the Cloud Run regions of a project (v1: the v2
// API has no location list, and its service list takes no "-" wildcard).
const runLocationsAPI = "https://run.googleapis.com/v1/"

// ProjectService is a Cloud Run service or a Cloud Run job, with its
// region. For a job, Template.Containers are the containers of the task
// template, and Kind is "job".
type ProjectService struct {
	Service
	Region string
	Kind   string // "service" or "job"
}

// listJobs returns the Cloud Run jobs of a region as ProjectService.
func listJobs(ctx context.Context, api API, project, region string) ([]ProjectService, error) {
	var all []ProjectService
	err := pages.Each(20, func(tok string) (string, error) {
		var out struct {
			Jobs []struct {
				Name     string            `json:"name"`
				Labels   map[string]string `json:"labels"`
				Template struct {
					Template struct {
						Containers json.RawMessage `json:"containers"`
					} `json:"template"`
				} `json:"template"`
			} `json:"jobs"`
			Next string `json:"nextPageToken"`
		}
		u := fmt.Sprintf("%sprojects/%s/locations/%s/jobs", runAPI, project, region)
		if tok != "" {
			u += "?pageToken=" + url.QueryEscape(tok)
		}
		if err := api.Get(ctx, u, &out); err != nil {
			return "", err
		}
		for _, j := range out.Jobs {
			ps := ProjectService{Region: region, Kind: "job"}
			ps.Name, ps.Labels = j.Name, j.Labels
			if c := j.Template.Template.Containers; len(c) > 0 && string(c) != "null" {
				if err := json.Unmarshal(c, &ps.Template.Containers); err != nil {
					return "", fmt.Errorf("job %s: %w", lastPart(j.Name), err)
				}
			}
			all = append(all, ps)
		}
		return out.Next, nil
	})
	if err != nil {
		return nil, err
	}
	return all, nil
}

// ListAllServices returns the Cloud Run services and jobs of all regions
// of the project (read-only). jobvm uninstall uses it: an install in
// another region, the serverless runners of another install, or a
// service of the user can use the image repository or the token secret
// of this install. closed are the regions that the project cannot use
// (RegionClosed): they have no service. Any other error in one region is
// an error of the result: a caller then does not know all users.
func ListAllServices(ctx context.Context, api API, project string) (svcs []ProjectService, closed []string, err error) {
	var regions []string
	err = pages.Each(20, func(tok string) (string, error) {
		var out struct {
			Locations []struct {
				LocationID string `json:"locationId"`
			} `json:"locations"`
			Next string `json:"nextPageToken"`
		}
		u := runLocationsAPI + "projects/" + project + "/locations"
		if tok != "" {
			u += "?pageToken=" + url.QueryEscape(tok)
		}
		if err := api.Get(ctx, u, &out); err != nil {
			return "", err
		}
		for _, l := range out.Locations {
			if l.LocationID != "" {
				regions = append(regions, l.LocationID)
			}
		}
		return out.Next, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list the Cloud Run regions: %w", err)
	}
	slices.Sort(regions)
	res := make([][]ProjectService, len(regions))
	errs := make([]error, len(regions))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, r := range regions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = reqwork.Catch("the read of a region", func() error {
				ss, err := listServices(ctx, api, project, r)
				if err != nil {
					return err
				}
				for _, s := range ss {
					res[i] = append(res[i], ProjectService{Service: s, Region: r, Kind: "service"})
				}
				js, err := listJobs(ctx, api, project, r)
				if err != nil {
					return fmt.Errorf("jobs: %w", err)
				}
				res[i] = append(res[i], js...)
				return nil
			})
		}()
	}
	wg.Wait()
	var all []ProjectService
	for i, r := range regions {
		if errs[i] != nil {
			if RegionClosed(errs[i], r) {
				closed = append(closed, r)
				continue
			}
			return nil, closed, fmt.Errorf("list the Cloud Run services and jobs of %s: %w", r, errs[i])
		}
		all = append(all, res[i]...)
	}
	return all, closed, nil
}

// RegionClosed tells if err says that the project cannot use the region:
// an HTTP 403 or 404 "Permission denied on 'locations/REGION' (or it may
// not exist)" (a region that is not turned on for the project), or an
// org policy location restriction (constraints/gcp.resourceLocations). A
// project has no service in such a region. A denied read of a region
// that the project can use is not this: it keeps failing.
func RegionClosed(err error, region string) bool {
	if !IsDenied(err) && !IsNotFound(err) {
		return false
	}
	var he *HTTPError
	if !errors.As(err, &he) {
		return false
	}
	return strings.Contains(he.Msg, "Permission denied on 'locations/"+region+"'") ||
		strings.Contains(he.Msg, "constraints/gcp.resourceLocations")
}

// Installs returns the IDs of the JobVM installs that have a controller
// in svcs, sorted.
func Installs(svcs []ProjectService) []string {
	var out []string
	for _, s := range svcs {
		if s.Kind == "job" {
			continue
		}
		if id, ok := controllerInstall(s.Service); ok && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// InstallRegions returns the regions that have a controller of install id.
func InstallRegions(svcs []ProjectService, id string) []string {
	var out []string
	for _, s := range svcs {
		if s.Kind == "job" {
			continue
		}
		if v, ok := controllerInstall(s.Service); ok && v == id && !slices.Contains(out, s.Region) {
			out = append(out, s.Region)
		}
	}
	slices.Sort(out)
	return out
}

// whoUses names a Cloud Run service or job for a "keep it" line. own is
// true for the controller, the tasks and console services, and the
// serverless runners of install own in region: terraform destroy deletes
// them with the install.
func whoUses(s ProjectService, region, own string) (who string, isOwn bool) {
	if s.Kind != "job" {
		if id, ok := controllerInstall(s.Service); ok {
			return "the controller of install " + id, id == own && s.Region == region
		}
		if k := s.Labels["jobvm"]; (k == "tasks" || k == "console") && s.Labels[provider.LabelInstall] != "" {
			id := s.Labels[provider.LabelInstall]
			return "the " + k + " service of install " + id, id == own && s.Region == region
		}
	}
	if s.Labels["jobvm"] == "serverless" && s.Labels[provider.LabelInstall] != "" {
		id := s.Labels[provider.LabelInstall]
		return "the serverless runners of install " + id, id == own && s.Region == region
	}
	return "the Cloud Run " + s.Kind + " " + lastPart(s.Name) + " (" + s.Region + ")", false
}

// usersOf returns the names (whoUses) of the services and jobs that are
// not of install own in region and that match.
func usersOf(svcs []ProjectService, region, own string, match func(ProjectService) bool) []string {
	var out []string
	for _, s := range svcs {
		who, isOwn := whoUses(s, region, own)
		if isOwn || slices.Contains(out, who) || !match(s) {
			continue
		}
		out = append(out, who)
	}
	slices.Sort(out)
	return out
}

// ImageRepoUsers returns the Cloud Run services and jobs, in any region,
// that are not of install own in region and that have a container image
// in the Artifact Registry repository repo of the project in region: the
// controllers and the serverless runners of other installs, and other
// services. jobvm uninstall uses it: a delete of that repository stops
// them at their next deploy or start. svcs is the result of
// ListAllServices.
func ImageRepoUsers(svcs []ProjectService, project, region, repo, own string) []string {
	prefix := region + "-docker.pkg.dev/" + project + "/" + repo + "/"
	return usersOf(svcs, region, own, func(s ProjectService) bool {
		for _, c := range s.Template.Containers {
			if strings.HasPrefix(c.Image, prefix) {
				return true
			}
		}
		return false
	})
}

// secretID returns the secret name of a Secret Manager reference: NAME
// or projects/P/secrets/NAME.
func secretID(ref string) string {
	if _, after, ok := strings.Cut(ref, "/secrets/"); ok {
		ref = after
	}
	return strings.TrimSuffix(lastPart(ref), "/")
}

// TokenSecret returns the secret of GITHUB_TOKEN of the controller of
// install own in region (token mode; the Terraform github_auth.secret_id).
// found is false when the controller service does not exist. name is ""
// when the controller has no GITHUB_TOKEN (App mode).
func TokenSecret(svcs []ProjectService, region, own string) (name string, found bool) {
	for _, s := range svcs {
		if s.Kind == "job" {
			continue
		}
		if id, ok := controllerInstall(s.Service); !ok || id != own || s.Region != region {
			continue
		}
		if len(s.Template.Containers) == 0 {
			return "", true
		}
		for _, e := range s.Template.Containers[0].Env {
			if e.Name == "GITHUB_TOKEN" && e.ValueSource != nil {
				return secretID(e.ValueSource.SecretKeyRef.Secret), true
			}
		}
		return "", true
	}
	return "", false
}

// SecretUsers returns the Cloud Run services and jobs (not of install own
// in region) that read the secret name in an env variable.
func SecretUsers(svcs []ProjectService, region, name, own string) []string {
	return usersOf(svcs, region, own, func(s ProjectService) bool {
		for _, c := range s.Template.Containers {
			for _, e := range c.Env {
				if e.ValueSource != nil && secretID(e.ValueSource.SecretKeyRef.Secret) == name {
					return true
				}
			}
		}
		return false
	})
}
