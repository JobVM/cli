// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

const (
	mirrorRepoName     = "projects/p1/locations/us-central1/repositories/jobvm-dockerhub"
	buildcacheRepoName = "projects/p1/locations/us-central1/repositories/jobvm-buildcache"
)

func TestDockerCacheRepo(t *testing.T) {
	got, err := dockerCacheRepo("us-central1-docker.pkg.dev/p1/jobvm-buildcache")
	if err != nil || got != buildcacheRepoName {
		t.Errorf("got %q, %v", got, err)
	}
	for _, bad := range []string{"", "us-central1-docker.pkg.dev/p1", "gcr.io/p1/r", "us-central1-python.pkg.dev/p1/r", "us-central1-docker.pkg.dev/p1/r/x"} {
		if _, err := dockerCacheRepo(bad); err == nil {
			t.Errorf("dockerCacheRepo(%q): no error", bad)
		}
	}
}

func TestDockerCache(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache"), provider.Pass, "writable by the runner service account, 2 cleanup policies")

	// The reader role is not enough: the jobs push the cache.
	f = healthy(srv.URL)
	f.set("GET", artifactAPI+buildcacheRepoName+":getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/artifactregistry.reader", "members": []string{"serviceAccount:" + runSA}}}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache")
	want(t, r, provider.Fail, "cannot write")
	if r.Fix == "" {
		t.Error("no fix")
	}

	// The writer role on the project is also enough.
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/artifactregistry.writer", "members": []string{"serviceAccount:" + runSA}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache"), provider.Pass, "")

	f = healthy(srv.URL)
	f.set("GET", artifactAPI+buildcacheRepoName, map[string]any{"format": "DOCKER", "mode": "REMOTE_REPOSITORY"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache"), provider.Fail, "not a standard Docker repository")

	f = healthy(srv.URL)
	f.set("GET", artifactAPI+buildcacheRepoName, map[string]any{"format": "DOCKER", "mode": "STANDARD_REPOSITORY"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache"), provider.Warn, "no cleanup policies")

	f = healthy(srv.URL)
	f.set("GET", artifactAPI+buildcacheRepoName, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache"), provider.Fail, "not found")

	c := checker(t, healthy(srv.URL), srv, nil)
	delete(c.F.Env, "JOBVM_DOCKER_CACHE")
	want(t, runCheck(t, c, "gcp.docker-cache"), provider.Skip, "the Docker layer cache repository is off")
	c.F.Env["JOBVM_DOCKER_CACHE"] = "nonsense"
	want(t, runCheck(t, c, "gcp.docker-cache"), provider.Fail, "bad value")
}

func TestParseMirrors(t *testing.T) {
	got, err := parseMirrors("docker.io=https://us-central1-docker.pkg.dev/p1/jobvm-dockerhub,pypi=https://europe-west4-python.pkg.dev/p2/jobvm-pypi")
	if err != nil {
		t.Fatal(err)
	}
	want := []mirrorRepo{
		{Key: "docker.io", Name: mirrorRepoName},
		{Key: "pypi", Name: "projects/p2/locations/europe-west4/repositories/jobvm-pypi"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %+v, want %+v", got, want)
	}
	for _, bad := range []string{"docker.io", "npm=https://registry.npmjs.org/", "go=https://us-central1-go.pkg.dev/p1"} {
		if _, err := parseMirrors(bad); err == nil {
			t.Errorf("parseMirrors(%q): no error", bad)
		}
	}
}

func TestRegistryMirrors(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.registry-mirrors"), provider.Pass, "docker.io: "+mirrorRepoName+" (docker, remote, 1 cleanup policies)")

	// The reader role on the project is also enough.
	f.set("GET", artifactAPI+mirrorRepoName+":getIamPolicy", map[string]any{})
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/artifactregistry.reader", "members": []string{"serviceAccount:" + runSA}}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.registry-mirrors"), provider.Pass, "")

	f = healthy(srv.URL)
	f.set("GET", artifactAPI+mirrorRepoName+":getIamPolicy", map[string]any{})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.registry-mirrors")
	want(t, r, provider.Fail, "the runner service account cannot read")
	if r.Fix == "" {
		t.Error("no fix")
	}

	f = healthy(srv.URL)
	f.set("GET", artifactAPI+mirrorRepoName, map[string]any{"format": "DOCKER", "mode": "STANDARD_REPOSITORY"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.registry-mirrors"), provider.Fail, "not a remote repository")

	f = healthy(srv.URL)
	f.set("GET", artifactAPI+mirrorRepoName, &HTTPError{Code: 404})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.registry-mirrors"), provider.Fail, "not found")

	f.set("GET", artifactAPI+mirrorRepoName, &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.registry-mirrors"), provider.Skip, "no permission")

	c := checker(t, healthy(srv.URL), srv, nil)
	delete(c.F.Env, "JOBVM_REGISTRY_MIRRORS")
	want(t, runCheck(t, c, "gcp.registry-mirrors"), provider.Skip, "registry mirrors are off")
	c.F.Env["JOBVM_REGISTRY_MIRRORS"] = "docker.io=nonsense"
	want(t, runCheck(t, c, "gcp.registry-mirrors"), provider.Fail, "bad entry")
}

// TestDockerCacheBackend: gcp.docker-cache shows the backend of the
// automatic cache. The backend gha needs no registry repository.
func TestDockerCacheBackend(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL, envItem("JOBVM_CACHE_KEYLESS", "true"))
	c := checker(t, f, srv, nil)
	delete(c.F.Env, "JOBVM_DOCKER_CACHE")
	r := runCheck(t, c, "gcp.docker-cache")
	want(t, r, provider.Pass, "backend gha")
	want(t, r, provider.Pass, "token binding")

	f = healthy(srv.URL, envItem("JOBVM_DOCKER_CACHE_BACKEND", "registry"), envItem("JOBVM_DOCKER_CACHE_AUTO", "true"))
	r = runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache")
	if len(r.Details) == 0 || !strings.Contains(r.Details[0], "backend registry") {
		t.Errorf("details %q, want the backend registry first", r.Details)
	}

	f = healthy(srv.URL, envItem("JOBVM_DOCKER_CACHE_AUTO", "false"))
	r = runCheck(t, checker(t, f, srv, nil), "gcp.docker-cache")
	if len(r.Details) == 0 || !strings.Contains(r.Details[0], "automatic cache: off") {
		t.Errorf("details %q, want automatic cache: off", r.Details)
	}
}
