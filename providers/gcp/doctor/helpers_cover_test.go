// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestSmallHelpersTable(t *testing.T) {
	for in, want := range map[string]string{"us-central1-a": "us-central1", "nodash": "nodash", "-x": "-x"} {
		if got := regionOf(in); got != want {
			t.Errorf("regionOf(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"https://x/compute/v1/projects/p/zones/z": "projects/p/zones/z",
		"plain": "plain",
	} {
		if got := shortLink(in); got != want {
			t.Errorf("shortLink(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[float64]string{4: "4", 2.5: "2.5", 1e16: "1e+16", -3: "-3"} {
		if got := num(in); got != want {
			t.Errorf("num(%v) = %q, want %q", in, got, want)
		}
	}
	if share(1, 0) != 0 || share(1, 4) != 25 {
		t.Error("share wrong")
	}
	if median(nil) != 0 || median([]float64{3, 1, 2}) != 2 || median([]float64{4, 1, 2, 3}) != 2.5 {
		t.Error("median wrong")
	}
	in := []float64{3, 1}
	median(in)
	if in[0] != 3 {
		t.Error("median changed its input")
	}
}

func TestHasAnyAndImagePath(t *testing.T) {
	if !hasAny([]string{"a", "b"}, []string{"b"}) || hasAny([]string{"a"}, []string{"b"}) || hasAny(nil, nil) {
		t.Error("hasAny wrong")
	}
	got := imagePath("https://www.googleapis.com/compute/v1/projects/p/global/images/i")
	if got != "projects/p/global/images/i" {
		t.Errorf("imagePath = %q", got)
	}
}

func TestPreflightBillingTable(t *testing.T) {
	const url = billingAPI + "projects/test-proj/billingInfo"
	tests := []struct {
		name   string
		answer any
		want   provider.Status
		reason string
	}{
		{"enabled", map[string]any{"billingEnabled": true}, provider.Pass, ""},
		{"off", map[string]any{"billingEnabled": false}, provider.Fail, "billing is off"},
		{"api off", &HTTPError{Code: 403, Msg: "API has not been used in project"}, provider.Skip, "Cloud Billing API is off"},
		{"denied", &HTTPError{Code: 403, Msg: "permission denied"}, provider.Skip, "cannot read the billing info"},
		{"other error", &HTTPError{Code: 500, Msg: "boom"}, provider.Fail, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.set("GET", url, tt.answer)
			p := &Preflight{API: f, Project: "test-proj"}
			r := p.billing(context.Background())
			if r.Status != tt.want {
				t.Fatalf("status = %v (%s), want %v", r.Status, r.Reason, tt.want)
			}
			if !strings.Contains(r.Reason, tt.reason) {
				t.Errorf("reason = %q, want %q", r.Reason, tt.reason)
			}
		})
	}
}

func TestPreflightAccount(t *testing.T) {
	p := &Preflight{Account: func(context.Context) string { return "who" }}
	if got := p.account(context.Background()); got != "who" {
		t.Errorf("account = %q", got)
	}
}

func TestCanUseImageTable(t *testing.T) {
	const member = "serviceAccount:r@p.iam.gserviceaccount.com"
	pol := func(role string) map[string]any {
		return map[string]any{"bindings": []map[string]any{{"role": role, "members": []string{member}}}}
	}
	const imgPath = "projects/img/global/images/i"
	tests := []struct {
		name      string
		set       func(f *fakeAPI)
		path      string
		ok, known bool
	}{
		{"project role", func(f *fakeAPI) { f.set("POST", crmAPI+"projects/p:getIamPolicy", pol("roles/editor")) }, imgPath, true, true},
		{"image role", func(f *fakeAPI) {
			f.set("POST", crmAPI+"projects/p:getIamPolicy", pol("roles/viewer"))
			f.set("GET", computeAPI+imgPath+"/getIamPolicy", pol("roles/compute.imageUser"))
		}, imgPath, true, true},
		{"no role", func(f *fakeAPI) {
			f.set("POST", crmAPI+"projects/p:getIamPolicy", pol("roles/viewer"))
			f.set("GET", computeAPI+imgPath+"/getIamPolicy", pol("roles/viewer"))
		}, imgPath, false, true},
		{"family skips image policy", func(f *fakeAPI) {
			f.set("POST", crmAPI+"projects/p:getIamPolicy", pol("roles/viewer"))
		}, "projects/img/global/images/family/f", false, true},
		{"nothing readable", func(f *fakeAPI) {}, imgPath, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			tt.set(f)
			c := &Checker{API: f}
			ok, known := c.canUseImage(context.Background(), "p", tt.path, member)
			if ok != tt.ok || known != tt.known {
				t.Errorf("ok, known = %v, %v; want %v, %v", ok, known, tt.ok, tt.known)
			}
		})
	}
}
