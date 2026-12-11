// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import "testing"

func TestParseGuestBundles(t *testing.T) {
	g := ParseGuest(map[string]string{
		AttrBundlePrefix + "cache":   "mismatch",
		AttrBundlePrefix + "otelcol": " ok\n",
		AttrBundlePrefix + "other":   "mismatch", // not a known bundle
	})
	if len(g.Bundles) != 2 || g.Bundles["cache"] != BundleMismatch || g.Bundles["otelcol"] != BundleOK {
		t.Errorf("bundles %v", g.Bundles)
	}
	// A guest is not trusted: an unknown value is dropped.
	g = ParseGuest(map[string]string{AttrBundlePrefix + "cache": "fine; drop table"})
	if g.Bundles != nil {
		t.Errorf("bundles %v", g.Bundles)
	}
	if g := ParseGuest(nil); g.Bundles != nil {
		t.Errorf("no attributes: bundles %v", g.Bundles)
	}
}

func TestParseGuestFetches(t *testing.T) {
	g := ParseGuest(map[string]string{
		AttrFetchPrefix + "cache":   "tries=8 seconds=140 curl_exit=56 http=0 connect=403",
		AttrFetchPrefix + "otelcol": "tries=3 seconds=24 curl_exit=0 http=200\n",
		AttrFetchPrefix + "other":   "tries=2 seconds=1 curl_exit=0 http=200", // not a known bundle
	})
	want := map[string]Fetch{
		"cache":   {Tries: 8, Seconds: 140, CurlExit: 56, Connect: 403},
		"otelcol": {Tries: 3, Seconds: 24, HTTP: 200},
	}
	if len(g.Fetches) != 2 || g.Fetches["cache"] != want["cache"] || g.Fetches["otelcol"] != want["otelcol"] {
		t.Errorf("fetches %+v", g.Fetches)
	}
	// A guest is not trusted: a bad value is dropped.
	for _, v := range []string{
		"", "tries=0 seconds=1", "tries=101 seconds=1", "tries=2 seconds=-1",
		"tries=2 seconds=3601", "tries=2 curl_exit=256", "tries=2 http=1000", "fine",
		"tries=2 connect=-1", "tries=2 connect=1000",
	} {
		if g := ParseGuest(map[string]string{AttrFetchPrefix + "cache": v}); g.Fetches != nil {
			t.Errorf("%q: fetches %+v", v, g.Fetches)
		}
	}
	if g := ParseGuest(nil); g.Fetches != nil {
		t.Errorf("no attributes: fetches %v", g.Fetches)
	}
}
