// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/provider"
)

const vmToken = "glrt-VMTEST-SECRET-0123456789"

// vmNonce and vmURL are the token fetch values of the tests.
const (
	vmNonce = "bm9uY2Utb2YtdGhlLXRlc3Q"
	vmURL   = "https://jobvm-ctl.example.com"
)

func vmForge(url string) *gitlab.Forge {
	return &gitlab.Forge{Client: &gitlab.Client{BaseURL: url, Token: "glpat-test"}}
}

func vmCred() provider.RunnerCredential {
	return provider.RunnerCredential{Scope: provider.ScopeLabelSet, RunnerID: 31, Name: "jobvm-dev-0123456789ab", Secret: vmToken}
}

func TestVMMetadata(t *testing.T) {
	base := map[string]string{
		"startup-script":        "#!/bin/bash",
		"jobvm-agent-gz":        "H4sIAAAA",
		"jobvm-jit-config":      "a GitHub JIT config",
		"jobvm-github-host":     "ghe.example.com",
		"jobvm-runner-version":  "2.338.2",
		"jobvm-installation-id": "7",
		"jobvm-labels":          "jobvm/cpu=2",
		"jobvm-cache-bucket":    "the-github-cache",
		"jobvm-cache-bundle":    "gs://b/jobvm-cache-{arch}.tar.gz",
		"jobvm-docker-cache":    "true",
		"jobvm-pool":            "true",
		"jobvm-isolation":       "standard",
		"jobvm-http-proxy":      "http://10.0.0.5:3128",
		"jobvm-region":          "europe-west4",
		// A base of an older controller: the token must not stay.
		gitlab.MetaRunnerToken: vmToken,
	}
	md, err := vmForge("https://gitlab.example.com/").VMMetadata(base, vmCred(),
		gitlab.VMJob{ProjectID: 380, JobID: 1977, Tag: "jobvm/cpu=4/ram=16", FetchNonce: vmNonce},
		gitlab.VMOptions{WaitTimeout: 5 * time.Minute, CacheBucket: "acme-gitlab-cache", TokenURL: vmURL})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		gitlab.MetaForge:       "gitlab",
		gitlab.MetaForgeURL:    "https://gitlab.example.com",
		gitlab.MetaTokenFetch:  vmNonce,
		gitlab.MetaTokenURL:    vmURL,
		"jobvm-isolation":      "strict",
		gitlab.MetaTag:         "jobvm/cpu=4/ram=16",
		gitlab.MetaWaitTimeout: "300",
		gitlab.MetaCacheBucket: "acme-gitlab-cache",
		gitlab.MetaProjectID:   "380",
		gitlab.MetaJobHint:     "1977",
		// The agent loader (agent_delivery = "gzip") in startup-script
		// needs the agent in jobvm-agent-gz: both or neither.
		"startup-script":   "#!/bin/bash",
		"jobvm-agent-gz":   "H4sIAAAA",
		"jobvm-http-proxy": "http://10.0.0.5:3128",
		"jobvm-region":     "europe-west4",
	}
	for k, v := range want {
		if md[k] != v {
			t.Errorf("%s = %q, want %q", k, md[k], v)
		}
	}
	for _, k := range []string{"jobvm-jit-config", "jobvm-github-host", "jobvm-runner-version", "jobvm-installation-id",
		"jobvm-labels", "jobvm-cache-bucket", "jobvm-cache-bundle", "jobvm-docker-cache", "jobvm-pool", "jobvm-strict-egress-allow",
		gitlab.MetaRunnerToken} {
		if v, ok := md[k]; ok {
			t.Errorf("%s = %q, want no key (GitHub only)", k, v)
		}
	}
	if len(md) != len(want) {
		t.Errorf("%d keys, want %d: %v", len(md), len(want), keys(md))
	}
	// The metadata has no token (TM-1): the agent fetches it.
	for k, v := range md {
		if strings.Contains(v, "VMTEST-SECRET") {
			t.Errorf("the token is in %s", k)
		}
	}
	if base["jobvm-isolation"] != "standard" || base["jobvm-jit-config"] == "" || base[gitlab.MetaRunnerToken] == "" {
		t.Error("VMMetadata changed the base map")
	}
}

func TestPoolMetadata(t *testing.T) {
	base := map[string]string{
		"startup-script":            "#!/bin/bash",
		"jobvm-agent-gz":            "H4sIAAAA",
		"jobvm-pool":                "fleet-small",
		"enable-oslogin":            "TRUE",
		"jobvm-disk":                "hyperdisk-balanced",
		"jobvm-isolation":           "standard",
		"jobvm-jit-config":          "jit",
		"jobvm-runner-version":      "2.338.2",
		"jobvm-cache-bucket":        "gh-cache",
		"jobvm-cache-bundle":        "gs://b/jobvm-cache-{arch}.tar.gz",
		"jobvm-docker-cache":        "true",
		"jobvm-labels":              "jobvm/cpu=4",
		gitlab.MetaRunnerToken:      vmToken,
		gitlab.MetaTokenFetch:       vmNonce,
		gitlab.MetaTokenURL:         vmURL,
		gitlab.MetaForgeURL:         "https://gitlab.example.com",
		"jobvm-otelcol-bundle":      "gs://b/otelcol.tar.gz",
		"jobvm-strict-egress":       "allowlist",
		"jobvm-strict-egress-allow": "pypi.org",
	}
	md := vmForge("https://gitlab.example.com").PoolMetadata(base)
	want := map[string]string{
		"startup-script":            "#!/bin/bash",
		"jobvm-agent-gz":            "H4sIAAAA",
		"jobvm-pool":                "fleet-small",
		"enable-oslogin":            "TRUE",
		"jobvm-disk":                "hyperdisk-balanced",
		"jobvm-isolation":           "strict",
		gitlab.MetaForge:            "gitlab",
		"jobvm-otelcol-bundle":      "gs://b/otelcol.tar.gz",
		"jobvm-strict-egress":       "allowlist",
		"jobvm-strict-egress-allow": "pypi.org",
	}
	if len(md) != len(want) {
		t.Fatalf("%d keys, want %d: %v", len(md), len(want), keys(md))
	}
	for k, v := range want {
		if md[k] != v {
			t.Errorf("%s = %q, want %q", k, md[k], v)
		}
	}
	if base["jobvm-isolation"] != "standard" || base[gitlab.MetaTokenFetch] != vmNonce {
		t.Error("PoolMetadata changed the base map")
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestVMMetadataDefaults(t *testing.T) {
	md, err := vmForge("").VMMetadata(nil, vmCred(), gitlab.VMJob{Tag: "jobvm/runner=big", FetchNonce: vmNonce}, gitlab.VMOptions{TokenURL: vmURL})
	if err != nil {
		t.Fatal(err)
	}
	if md[gitlab.MetaForgeURL] != gitlab.DefaultURL || md[gitlab.MetaWaitTimeout] != "120" {
		t.Errorf("url %q, wait %q", md[gitlab.MetaForgeURL], md[gitlab.MetaWaitTimeout])
	}
	for _, k := range []string{gitlab.MetaCacheBucket, gitlab.MetaProjectID, gitlab.MetaJobHint} {
		if _, ok := md[k]; ok {
			t.Errorf("%s is set", k)
		}
	}
}

// With the egress allow list, the job user reaches GitLab (git clone) and
// GCS (the cache URLs) only through the egress proxy of the VM.
func TestVMMetadataEgressAllow(t *testing.T) {
	base := map[string]string{"jobvm-strict-egress": "allowlist", "jobvm-strict-egress-allow": "pypi.org, gitlab.example.com:8443,pypi.org"}
	md, err := vmForge("https://gitlab.example.com:8443").VMMetadata(base, vmCred(), gitlab.VMJob{Tag: "jobvm/cpu=2", FetchNonce: vmNonce},
		gitlab.VMOptions{CacheBucket: "acme-cache", TokenURL: vmURL})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := md["jobvm-strict-egress-allow"], "pypi.org,gitlab.example.com:8443,storage.googleapis.com"; got != want {
		t.Errorf("allow = %q, want %q", got, want)
	}
	md, err = vmForge("https://gitlab.example.com").VMMetadata(map[string]string{"jobvm-strict-egress": "allowlist"}, vmCred(),
		gitlab.VMJob{Tag: "jobvm/cpu=2", FetchNonce: vmNonce}, gitlab.VMOptions{TokenURL: vmURL})
	if err != nil {
		t.Fatal(err)
	}
	if got := md["jobvm-strict-egress-allow"]; got != "gitlab.example.com" {
		t.Errorf("allow = %q, want gitlab.example.com", got)
	}
}

func TestVMMetadataRefuses(t *testing.T) {
	cred := vmCred()
	job := gitlab.VMJob{Tag: "jobvm/cpu=2", FetchNonce: vmNonce}
	cases := []struct {
		name string
		url  string
		cred func(*provider.RunnerCredential)
		job  func(*gitlab.VMJob)
		opt  gitlab.VMOptions
		want string
	}{
		{name: "job scope", cred: func(c *provider.RunnerCredential) { c.Scope = provider.ScopeJob }, want: "scope"},
		{name: "no token", cred: func(c *provider.RunnerCredential) { c.Secret = "" }, want: "runner token"},
		{name: "quote in token", cred: func(c *provider.RunnerCredential) { c.Secret = vmToken + `"` }, want: "runner token"},
		{name: "new line in token", cred: func(c *provider.RunnerCredential) { c.Secret = vmToken + "\n" }, want: "runner token"},
		{name: "http", url: "http://gitlab.example.com", want: "https"},
		{name: "user in url", url: "https://u@gitlab.example.com", want: "https"},
		{name: "query", url: "https://gitlab.example.com/?x=1", want: "https"},
		{name: "no tag", job: func(j *gitlab.VMJob) { j.Tag = "" }, want: "not one JobVM tag"},
		{name: "other tag", job: func(j *gitlab.VMJob) { j.Tag = "docker" }, want: "not one JobVM tag"},
		{name: "bad tag", job: func(j *gitlab.VMJob) { j.Tag = "jobvm/cpu=abc" }, want: "not one JobVM tag"},
		{name: "short wait", opt: gitlab.VMOptions{WaitTimeout: 5 * time.Second}, want: "wait timeout"},
		{name: "long wait", opt: gitlab.VMOptions{WaitTimeout: 2 * time.Hour}, want: "wait timeout"},
		{name: "part second", opt: gitlab.VMOptions{WaitTimeout: 15500 * time.Millisecond}, want: "wait timeout"},
		{name: "bad bucket", opt: gitlab.VMOptions{CacheBucket: "Acme_Cache"}, want: "bucket"},
		{name: "no nonce", job: func(j *gitlab.VMJob) { j.FetchNonce = "" }, want: "nonce"},
		{name: "short nonce", job: func(j *gitlab.VMJob) { j.FetchNonce = "abc" }, want: "nonce"},
		{name: "quote in nonce", job: func(j *gitlab.VMJob) { j.FetchNonce = vmNonce + `"` }, want: "nonce"},
		{name: "no token url", opt: gitlab.VMOptions{TokenURL: "-"}, want: "controller URL"},
		{name: "http token url", opt: gitlab.VMOptions{TokenURL: "http://jobvm-ctl.example.com"}, want: "controller URL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cr, j := cred, job
			if c.cred != nil {
				c.cred(&cr)
			}
			if c.job != nil {
				c.job(&j)
			}
			u := c.url
			if u == "" {
				u = "https://gitlab.example.com"
			}
			o := c.opt
			switch o.TokenURL {
			case "":
				o.TokenURL = vmURL
			case "-":
				o.TokenURL = ""
			}
			md, err := vmForge(u).VMMetadata(nil, cr, j, o)
			if err == nil {
				t.Fatalf("no error, metadata %v", keys(md))
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q, want %q", err, c.want)
			}
			// No text form of the error has the token.
			var b strings.Builder
			slog.New(slog.NewTextHandler(&b, nil)).Error("launch", "err", err, "cred", cr)
			for _, s := range []string{err.Error(), fmt.Sprintf("%+v", err), b.String()} {
				if strings.Contains(s, "VMTEST-SECRET") {
					t.Errorf("the token is in %q", s)
				}
			}
		})
	}
}
