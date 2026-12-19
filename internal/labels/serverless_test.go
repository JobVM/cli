// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"strings"
	"testing"
)

func TestServerlessRuntime(t *testing.T) {
	for _, c := range []struct {
		labels []string
		cpu    int
		cpuMax int
		ram    int
	}{
		{[]string{"jobvm/runtime=serverless"}, ServerlessDefaultCPU, 0, 0},
		{[]string{"jobvm/runtime=cloudrun"}, ServerlessDefaultCPU, 0, 0},
		{[]string{"jobvm/cpu=4/runtime=serverless"}, 4, 0, 0},
		{[]string{"jobvm/runtime=serverless/cpu=2+4/ram=8"}, 2, 4, 8},
		{[]string{"jobvm", "runtime=serverless"}, ServerlessDefaultCPU, 0, 0},
		{[]string{"runs-on=1/runtime=serverless/cpu=2"}, 2, 0, 0},
		{[]string{"jobvm/runtime=serverless/max-hours=1/env=staging"}, ServerlessDefaultCPU, 0, 0},
	} {
		s, err := Parse(c.labels)
		if err != nil {
			t.Fatalf("%v: %v", c.labels, err)
		}
		if !s.IsServerless() || s.CPU != c.cpu || s.CPUMax != c.cpuMax || s.RAMGB != c.ram {
			t.Errorf("%v: got runtime %q cpu %d+%d ram %d", c.labels, s.Runtime, s.CPU, s.CPUMax, s.RAMGB)
		}
	}
	for _, l := range []string{"jobvm/runtime=vm", "jobvm"} {
		s, err := Parse([]string{l})
		if err != nil || s.IsServerless() || s.CPU != 2 {
			t.Errorf("%s: %+v %v", l, s, err)
		}
	}
}

func TestServerlessRejectsVMKeys(t *testing.T) {
	for _, part := range []string{
		"os=windows", "type=e2-small", "family=n2d", "zone=us-central1-a",
		"disk=200", "disk-type=pd-ssd", "gpu=l4", "sticky=deps", "sticky-save=always", "ssh=true", "private=true",
		"worker-pool=p1", "extras=tmpfs", "extras=local-ssd", "nested-virt=true", "extras=docker-cache", "extras=docker-nosync",
		"extras=ebpf", "extras=otel", "extras=go-cache", "isolation=strict", "spot=spot-only",
	} {
		_, err := Parse([]string{"jobvm/runtime=serverless/" + part})
		if err == nil || !strings.Contains(err.Error(), "runtime=serverless does not support") {
			t.Errorf("%s: want a label error, got %v", part, err)
		}
	}
	if _, err := Parse([]string{"jobvm/runtime=lambda"}); err == nil {
		t.Error("runtime=lambda: want an error")
	}
	// Keys without a VM meaning stay valid.
	for _, part := range []string{"spot=false", "retry=false", "extras=no-build-cache", "isolation=standard", "arch=x64"} {
		if _, err := Parse([]string{"jobvm/runtime=serverless/" + part}); err != nil {
			t.Errorf("%s: %v", part, err)
		}
	}
}

func TestServerlessImage(t *testing.T) {
	for _, c := range []struct {
		label, want string
	}{
		{"jobvm/runtime=serverless", ServerlessDefaultImage},
		{"jobvm/runtime=serverless/image=node", "node"},
		{"jobvm/runtime=serverless/image=Python", "python"},
		{"jobvm/image=node/runtime=serverless/cpu=2", "node"},
		{"runs-on=1/runtime=serverless/image=python", "python"},
	} {
		s, err := Parse([]string{c.label})
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if got := s.ServerlessImage(); got != c.want {
			t.Errorf("%s: image %q, want %q", c.label, got, c.want)
		}
	}
	// A path, a RunsOn image id or a name with "-" is not a serverless image name.
	for _, part := range []string{"image=projects/p/global/images/x", "image=ubuntu24-full-x64", "image=my-node", "image=1node", "image=abcdefghijklm"} {
		// The array form: a path has "/".
		_, err := Parse([]string{"jobvm", "runtime=serverless", part})
		if err == nil || !strings.Contains(err.Error(), "image=NAME") {
			t.Errorf("%s: want an image name error, got %v", part, err)
		}
	}
	// A VM job keeps image= as an alias.
	s, err := Parse([]string{"jobvm/image=full"})
	if err != nil || s.IsServerless() || s.Image != "full" {
		t.Errorf("vm image=full: %+v %v", s, err)
	}
}
