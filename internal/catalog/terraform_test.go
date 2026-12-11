// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import "testing"

// terraformJSON is the output of jsonencode in terraform/fleets.tf for a
// sample config (tofu console, 2026-11-21). Terraform writes nulls and
// defaults for all optional attributes.
const terraformJSON = `{"fleets":{"big":{"allowed_repos":["acme/*"],"labels":"","locked":[],"max_vms":0,"pool":null,"runner":"16cpu-linux-x64","runner_group":"","scale_set":false,"scale_set_url":""},"linux-small":{"allowed_repos":[],"labels":"","locked":[],"max_vms":10,"pool":{"mode":"suspend","schedule":[{"cron":"0 8 * * 1-5","size":4},{"cron":"0 19 * * 1-5","size":0}],"size":2,"spot":false,"timezone":"Europe/Kyiv"},"runner":"quad","runner_group":"ci","scale_set":true,"scale_set_url":""}},"images":{"jobvm":"projects/p/global/images/family/jobvm-runner-ubuntu-2404"},"presets":{"quad":{"labels":"cpu=4/image=jobvm","locked":["cpu"],"pool":null}},"scale_set_url":"https://github.com/acme"}`

func TestTerraformRendering(t *testing.T) {
	c, err := Parse([]byte(terraformJSON))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Pools()) != 1 || len(c.ScaleSetFleets()) != 1 || c.Fleets["big"].Pool != nil {
		t.Fatalf("pools %d, scale sets %d", len(c.Pools()), len(c.ScaleSetFleets()))
	}
	r, err := c.Resolve([]string{"jobvm/fleet=big"}, "acme/x")
	if err != nil || r.Spec.CPU != 16 {
		t.Fatalf("%+v %v", r, err)
	}
}
