// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import "testing"

func TestClassifyImage(t *testing.T) {
	d := "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	for _, c := range []struct {
		img, kind string
		public    bool
		digest    string
	}{
		{"ghcr.io/jobvm/controller@" + d, "public", true, d},
		{"ghcr.io/jobvm/controller:v0.1.0", "public", true, ""},
		{"docker.io/jobvm/controller@" + d, "mirror", true, d},
		{"jobvm/controller:v0.1.0", "mirror", true, ""},
		{"quay.io/jobvm/controller@" + d, "mirror", true, d},
		{"europe-west4-docker.pkg.dev/p/jobvm-images/jobvm/controller@" + d, "proxy", true, d},
		{"us-central1-docker.pkg.dev/p/jobvm/controller:latest", "registry", false, ""},
		{"us-central1-docker.pkg.dev/p/x-images/other/controller@" + d, "registry", false, d},
		{"ghcr.io/acme/controller@" + d, "other", false, d},
		{"localhost:5000/controller", "other", false, ""},
	} {
		got := ClassifyImage(c.img)
		if got.Kind != c.kind || got.Public != c.public || got.Digest != c.digest {
			t.Errorf("%s: %+v, want %s public %v digest %q", c.img, got, c.kind, c.public, c.digest)
		}
		if got.String() == "" {
			t.Errorf("%s: no text", c.img)
		}
	}
}
