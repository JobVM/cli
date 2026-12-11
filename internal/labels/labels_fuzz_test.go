// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"errors"
	"strings"
	"testing"
)

// The fuzz tests of this file run in CI for 30 s each (nightly, the
// workflow fuzz.yml). Run one locally:
//
//	go test -run '^$' -fuzz '^FuzzParse$' -fuzztime 60s ./internal/labels/

// labelSeeds are job labels from the unit tests of this package: the
// JobVM syntax, the RunsOn syntax, and bad forms. One seed is one job;
// "\n" separates the labels of the job.
var labelSeeds = []string{
	"jobvm",
	"jobvm/cpu=4",
	"jobvm/cpu=4+8/ram=16+",
	"jobvm/cpu=+4",
	"jobvm/cpu=x",
	"jobvm/arch=arm64/image=ubuntu24-full-x64",
	"jobvm/family=C3D+n2d+c4*+n2d",
	"jobvm/family=c4**",
	"jobvm/gpu=nvidia-tesla-t4:2",
	"jobvm/gpu=l4:x",
	"jobvm/extras=tmpfs+nested-virt+docker-cache+ebpf+otel",
	"jobvm/extras=ebpf+no-ebpf",
	"jobvm/image=node/runtime=serverless/cpu=2",
	"jobvm/os=windows/arch=arm64",
	"jobvm/isolation=Strict",
	"jobvm/env=",
	"jobvm/nope=1",
	"jobvm/fleet=a_b",
	"jobvm/worker-pool=!a+!b",
	"jobvm/worker-pool=a+!b",
	"self-hosted\njobvm\ncpu=4",
	"runs-on",
	"runs-on=12345/runner=2cpu-linux-x64",
	"runs-on=12345/runner=2cpu-linux-x64/env=staging",
	"runs-on/fleet=linux-small/env=production",
	"runs-on/pool=small-x64",
	"runs-on=12345/cpu=4+16/ram=16+64",
	"runs-on=12345,cpu=4,ram=16,family=m8a+m8i-flex,image=ubuntu22-full-x64",
	"runs-on=12345\ncpu=4\nfamily=c7a",
	"self-hosted\nruns-on=12345\nram=16",
	"runs-on=12345-2/cpu=8",
	"runs-on=12345/family=c8a.2xlarge",
	"runs-on=12345/family=m8i.*+m8a",
	"runs-on=12345/family=c8i+m8i+r8i/cpu=2+4/nested-virt/image=windows25-full-x64",
	"runs-on=12345/family=i7ie.2xlarge/image=ubuntu24-full-x64",
	"runs-on=12345/family=mac2/cpu=4",
	"runs-on=12345/gpu=l4:2",
	"runs-on=12345/region=eu-west-1",
	"runs-on=12345/ami=ami-0123456789abcdef0",
	"runs-on=12345/disk=large",
	"runs-on=12345/extras=s3-cache+ecr-cache+ecr-pull-through+tmpfs+efs+otel",
	"runs-on=12345\nnested-virt",
	"jobvm/cpu=4\nruns-on=1",
	"ubuntu-latest",
	"",
}

func split(s string) []string { return strings.Split(s, "\n") }

// FuzzParse parses any job labels. Parse must not panic. A label set is
// a JobVM job (IsJobVM) exactly when Parse does not say ErrNotJobVM.
// Parts must not panic.
func FuzzParse(f *testing.F) {
	for _, s := range labelSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ls := split(s)
		_, err := Parse(ls)
		if errors.Is(err, ErrNotJobVM) == IsJobVM(ls) {
			t.Fatalf("labels %q: Parse error %v, IsJobVM %v", ls, err, IsJobVM(ls))
		}
		_ = Parts(ls)
	})
}

// FuzzFromRunsOn translates any RunsOn parts. It must not panic, and a
// translation without an error must give parts that the JobVM syntax
// accepts or refuses with an error (never a panic).
func FuzzFromRunsOn(f *testing.F) {
	for _, s := range labelSeeds {
		if strings.HasPrefix(s, "runs-on") {
			f.Add(strings.Join(splitRunsOn(strings.ReplaceAll(s, "\n", "/")), "\n"))
		}
	}
	f.Fuzz(func(t *testing.T, s string) {
		parts, _, err := FromRunsOn(split(s))
		if err != nil {
			return
		}
		_, _ = Parse([]string{Prefix + "/" + strings.Join(parts, "/")})
	})
}

// FuzzParsePlainLabels reads any JOBVM_PLAIN_LABELS text. A map that it
// accepts must have lower-case keys, and each value must parse.
func FuzzParsePlainLabels(f *testing.F) {
	for _, s := range []string{
		`{"Dependabot":"cpu=2/ram=8/","code-scanning":"fleet=codeql","bare":""}`,
		` `, `[]`, `{"self-hosted":"cpu=2"}`, `{"ubuntu-latest":"cpu=2"}`, `{"a/b":"cpu=2"}`,
		`{"dependabot":"cpu=x"}`, `{"Dependabot":"cpu=2","dependabot":"cpu=4"}`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		m, err := ParsePlainLabels(s)
		if err != nil {
			return
		}
		for k, v := range m {
			if k != strings.ToLower(k) {
				t.Fatalf("key %q is not lower case", k)
			}
			if _, err := Parse([]string{Prefix + "/" + v}); err != nil {
				t.Fatalf("key %q: the value %q was accepted, but it does not parse: %v", k, v, err)
			}
		}
	})
}
