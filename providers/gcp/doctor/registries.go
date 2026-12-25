// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// --- Registry mirrors (terraform/registries.tf, docs/registries.md) -----

const artifactAPI = "https://artifactregistry.googleapis.com/v1/"

// mirrorRepo is one entry of JOBVM_REGISTRY_MIRRORS.
type mirrorRepo struct {
	Key  string // docker.io, pypi, ...
	Name string // projects/P/locations/R/repositories/REPO
}

// parseMirrors reads KEY=https://REGION-FORMAT.pkg.dev/PROJECT/REPO,...
func parseMirrors(s string) ([]mirrorRepo, error) {
	var out []mirrorRepo
	for _, kv := range strings.Split(s, ",") {
		if kv = strings.TrimSpace(kv); kv == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		u, err := url.Parse(v)
		if !ok || err != nil || !strings.HasSuffix(u.Host, ".pkg.dev") {
			return nil, fmt.Errorf("bad entry %q", kv)
		}
		host := strings.TrimSuffix(u.Host, ".pkg.dev")
		i := strings.LastIndex(host, "-")
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if i <= 0 || len(parts) != 2 {
			return nil, fmt.Errorf("bad entry %q", kv)
		}
		out = append(out, mirrorRepo{Key: k, Name: fmt.Sprintf("projects/%s/locations/%s/repositories/%s", parts[0], host[:i], parts[1])})
	}
	return out, nil
}

// registryMirrors checks that each mirror repository exists, is a remote
// repository, and that the runner service account can read it.
func (c *Checker) registryMirrors(ctx context.Context) provider.Result {
	raw := c.F.Get("JOBVM_REGISTRY_MIRRORS", "")
	if raw == "" {
		if c.F.Service == nil {
			return skip("controller env unknown")
		}
		return skip("registry mirrors are off (no JOBVM_REGISTRY_MIRRORS)")
	}
	repos, err := parseMirrors(raw)
	if err != nil {
		return fail("terraform apply (registries.tf sets JOBVM_REGISTRY_MIRRORS)", "JOBVM_REGISTRY_MIRRORS: %v", err)
	}
	sa := "serviceAccount:" + c.F.RunnerSA()
	var problems, details []string
	fix := "terraform apply"
	type mirrorRepo struct {
		Format          string         `json:"format"`
		Mode            string         `json:"mode"`
		CleanupPolicies map[string]any `json:"cleanupPolicies"`
	}
	type mirrorRead struct {
		repo           mirrorRepo
		policy         policy
		err, policyErr error
	}
	reads := make([]mirrorRead, len(repos))
	together(len(repos), func(i int) {
		rd := &reads[i]
		if rd.err = c.API.Get(ctx, artifactAPI+repos[i].Name, &rd.repo); rd.err == nil && rd.repo.Mode == "REMOTE_REPOSITORY" {
			rd.policyErr = c.API.Get(ctx, artifactAPI+repos[i].Name+":getIamPolicy", &rd.policy)
		}
	})
	for i, m := range repos {
		repo := reads[i].repo
		if err := reads[i].err; err != nil {
			if IsNotFound(err) {
				problems = append(problems, m.Key+": repository "+m.Name+" not found")
				continue
			}
			return c.apiErr("get repository "+m.Name, err)
		}
		if repo.Mode != "REMOTE_REPOSITORY" {
			problems = append(problems, fmt.Sprintf("%s: %s is %s, not a remote repository", m.Key, m.Name, repo.Mode))
			continue
		}
		if err := reads[i].policyErr; err != nil {
			return c.apiErr("get repository IAM policy", err)
		}
		if !hasRole(reads[i].policy.roles(sa), "roles/artifactregistry.reader") {
			pp, err := c.projectPolicy(ctx)
			if err != nil {
				return c.apiErr("get project IAM policy", err)
			}
			if !hasRole(pp.roles(sa), "roles/artifactregistry.reader") {
				problems = append(problems, m.Key+": the runner service account cannot read "+m.Name)
				fix = "terraform apply, or grant roles/artifactregistry.reader on the repository to " + c.F.RunnerSA()
				continue
			}
		}
		d := fmt.Sprintf("%s: %s (%s, remote, %d cleanup policies)", m.Key, m.Name, strings.ToLower(repo.Format), len(repo.CleanupPolicies))
		details = append(details, d)
	}
	if len(problems) > 0 {
		r := fail(fix, "%s", strings.Join(problems, "; "))
		r.Items = core.FactItems(provider.Low, problems...)
		r.Details = details
		return r
	}
	r := pass("%d mirror repositories are remote and readable by the runner service account", len(repos))
	r.Details = details
	return r
}

// --- Docker layer cache (terraform/docker_cache.tf, docs/docker-cache.md) ---

// dockerCacheRepo turns REGION-docker.pkg.dev/PROJECT/REPO into the
// resource name projects/PROJECT/locations/REGION/repositories/REPO.
func dockerCacheRepo(s string) (string, error) {
	parts := strings.Split(strings.Trim(s, "/"), "/")
	host, ok := strings.CutSuffix(parts[0], "-docker.pkg.dev")
	if !ok || host == "" || len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return "", fmt.Errorf("bad value %q (want REGION-docker.pkg.dev/PROJECT/REPO)", s)
	}
	return fmt.Sprintf("projects/%s/locations/%s/repositories/%s", parts[1], host, parts[2]), nil
}

// dockerCacheBackend is the backend of the automatic Docker layer cache
// (JOBVM_DOCKER_CACHE_BACKEND; the controller default is gha) and whether
// the automatic cache is on (JOBVM_DOCKER_CACHE_AUTO; the controller
// default is true for gha with the keyless cache). The same rules as
// dockerCacheAuto in cmd/controller/main.go.
func (c *Checker) dockerCacheBackend() (backend string, auto bool) {
	backend = c.F.Get("JOBVM_DOCKER_CACHE_BACKEND", "gha")
	switch backend {
	case "gha", "registry", "gate":
	default:
		backend = "gha"
	}
	def := backend == "gha" && c.F.Get("JOBVM_CACHE_KEYLESS", "") == "true"
	auto, _ = c.boolEnv("JOBVM_DOCKER_CACHE_AUTO", def)
	switch {
	case backend == "gha" && c.F.Get("JOBVM_CACHE_BUCKET", "") == "":
		auto = false
	case backend != "gha" && c.F.Get("JOBVM_DOCKER_CACHE", "") == "":
		auto = false
	case backend == "gate" && c.F.Get("JOBVM_DOCKER_CACHE_GATE", "") == "":
		auto = false
	}
	return backend, auto
}

// dockerCacheAutoLine tells the backend of the automatic cache.
func (c *Checker) dockerCacheAutoLine() string {
	backend, auto := c.dockerCacheBackend()
	if !auto {
		return "automatic cache: off (backend " + backend + ")"
	}
	switch backend {
	case "gha":
		mode := "keyless: ref scopes and the token binding"
		if c.F.Get("JOBVM_CACHE_KEYLESS", "") != "true" {
			mode = "direct mode: no security boundary"
		}
		return "automatic cache: on, backend gha (BuildKit type=gha on the JobVM cache server, bucket " + c.F.Get("JOBVM_CACHE_BUCKET", "") + "; " + mode + ")"
	case "gate":
		return "automatic cache: on, backend gate (a registry cache through the controller /v2/)"
	}
	return "automatic cache: on, backend registry (each job can write each cache tag; F-01)"
}

// dockerCache checks that the Docker layer cache repository exists, is a
// standard Docker repository with cleanup policies, and that the runner
// service account can write to it. The first detail line tells the backend
// of the automatic cache.
func (c *Checker) dockerCache(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	r := c.dockerCacheRepoCheck(ctx)
	line := c.dockerCacheAutoLine()
	r.Details = append([]string{line}, r.Details...)
	if r.Status == provider.Skip && strings.HasPrefix(line, "automatic cache: on") {
		// The gha backend needs no registry repository.
		return provider.Result{Status: provider.Pass, Reason: line + "; no registry repository (JOBVM_DOCKER_CACHE is not set)", Details: r.Details}
	}
	return r
}

// dockerCacheRepoCheck is the check of the registry repository.
func (c *Checker) dockerCacheRepoCheck(ctx context.Context) provider.Result {
	raw := c.F.Get("JOBVM_DOCKER_CACHE", "")
	if raw == "" {
		return skip("the Docker layer cache repository is off (no JOBVM_DOCKER_CACHE)")
	}
	name, err := dockerCacheRepo(raw)
	if err != nil {
		return fail("terraform apply (docker_cache.tf sets JOBVM_DOCKER_CACHE)", "JOBVM_DOCKER_CACHE: %v", err)
	}
	var repo struct {
		Format          string         `json:"format"`
		Mode            string         `json:"mode"`
		CleanupPolicies map[string]any `json:"cleanupPolicies"`
	}
	if err := c.API.Get(ctx, artifactAPI+name, &repo); err != nil {
		if IsNotFound(err) {
			return fail("terraform apply", "repository %s not found", name)
		}
		return c.apiErr("get repository "+name, err)
	}
	if repo.Format != "DOCKER" || (repo.Mode != "" && repo.Mode != "STANDARD_REPOSITORY") {
		return fail("terraform apply", "%s is %s %s, not a standard Docker repository", name, repo.Format, repo.Mode)
	}
	if gate := c.F.Get("JOBVM_DOCKER_CACHE_GATE", ""); gate != "" {
		return c.dockerCacheGate(ctx, gate)
	}
	sa := "serviceAccount:" + c.F.RunnerSA()
	var p policy
	if err := c.API.Get(ctx, artifactAPI+name+":getIamPolicy", &p); err != nil {
		return c.apiErr("get repository IAM policy", err)
	}
	if !hasRole(p.roles(sa), "roles/artifactregistry.writer") {
		pp, err := c.projectPolicy(ctx)
		if err != nil {
			return c.apiErr("get project IAM policy", err)
		}
		if !hasRole(pp.roles(sa), "roles/artifactregistry.writer") {
			return fail("terraform apply, or grant roles/artifactregistry.writer on the repository to "+c.F.RunnerSA(),
				"the runner service account cannot write to %s", name)
		}
	}
	if len(repo.CleanupPolicies) == 0 {
		return warn("terraform apply (set docker_layer_cache_days)", "%s has no cleanup policies; the cache grows without limit", name)
	}
	return pass("%s: standard Docker repository, writable by the runner service account, %d cleanup policies", name, len(repo.CleanupPolicies))
}

// dockerCacheGate checks the gate repository of design B
// (docker_layer_cache_gate, the design notes): a
// standard Docker repository with cleanup policies, writable by the
// controller service account and not writable by the runner service
// account.
func (c *Checker) dockerCacheGate(ctx context.Context, raw string) provider.Result {
	name, err := dockerCacheRepo(raw)
	if err != nil {
		return fail("terraform apply (docker_cache.tf sets JOBVM_DOCKER_CACHE_GATE)", "JOBVM_DOCKER_CACHE_GATE: %v", err)
	}
	var repo struct {
		Format          string         `json:"format"`
		Mode            string         `json:"mode"`
		CleanupPolicies map[string]any `json:"cleanupPolicies"`
	}
	if err := c.API.Get(ctx, artifactAPI+name, &repo); err != nil {
		if IsNotFound(err) {
			return fail("terraform apply", "gate repository %s not found", name)
		}
		return c.apiErr("get repository "+name, err)
	}
	if repo.Format != "DOCKER" || (repo.Mode != "" && repo.Mode != "STANDARD_REPOSITORY") {
		return fail("terraform apply", "%s is %s %s, not a standard Docker repository", name, repo.Format, repo.Mode)
	}
	var p policy
	if err := c.API.Get(ctx, artifactAPI+name+":getIamPolicy", &p); err != nil {
		return c.apiErr("get repository IAM policy", err)
	}
	pp, err := c.projectPolicy(ctx)
	if err != nil {
		return c.apiErr("get project IAM policy", err)
	}
	ctrl := "serviceAccount:" + c.F.ControllerSA()
	if !hasRole(p.roles(ctrl), "roles/artifactregistry.writer") && !hasRole(pp.roles(ctrl), "roles/artifactregistry.writer") {
		return fail("terraform apply (docker_cache.tf gives the controller the writer role on the gate repository)",
			"the controller service account cannot write to %s", name)
	}
	run := "serviceAccount:" + c.F.RunnerSA()
	if hasRole(p.roles(run), "roles/artifactregistry.writer") || hasRole(pp.roles(run), "roles/artifactregistry.writer") {
		return fail("remove roles/artifactregistry.writer of "+c.F.RunnerSA()+" on "+name+" and on the project",
			"the runner service account can write to the gate repository %s; a pull request job can then change the main scope", name)
	}
	if len(repo.CleanupPolicies) == 0 {
		return warn("terraform apply (set docker_layer_cache_days)", "%s has no cleanup policies; the cache grows without limit", name)
	}
	return pass("gate %s: standard Docker repository, writable by the controller only, %d cleanup policies", name, len(repo.CleanupPolicies))
}
