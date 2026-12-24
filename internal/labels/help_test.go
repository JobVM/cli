// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import "testing"

const seeKeys = " See https://jobvm.dev/docs/labels#label-keys"
const seeExtras = " See https://jobvm.dev/docs/labels#extras-values"

// TestLabelHelp: a wrong label gives the nearest valid name, or no guess.
func TestLabelHelp(t *testing.T) {
	for label, want := range map[string]string{
		// Unknown keys.
		"jobvm/cpus=4":            `labels: unknown key "cpus"; did you mean "cpu=4"?` + seeKeys,
		"jobvm/vcpu=4":            `labels: unknown key "vcpu"; did you mean "cpu=4"?` + seeKeys,
		"jobvm/cores=4":           `labels: unknown key "cores"; did you mean "cpu=4"?` + seeKeys,
		"jobvm/imge=full":         `labels: unknown key "imge"; did you mean "image=full"?` + seeKeys,
		"jobvm/fmaily=c4":         `labels: unknown key "fmaily"; did you mean "family=c4"?` + seeKeys,
		"jobvm/max_hours=2":       `labels: unknown key "max_hours"; did you mean "max-hours=2"?` + seeKeys,
		"jobvm/cpus=many":         `labels: unknown key "cpus"; did you mean "cpu"?` + seeKeys,
		"jobvm/docker-cache=true": `labels: unknown key "docker-cache"; did you mean "extras=docker-cache"?` + seeKeys,
		// An extra as a key: the hint keeps the meaning of the value.
		"jobvm/unsafe-io=false":   `labels: unknown key "unsafe-io"; did you mean "extras=no-unsafe-io"?` + seeKeys,
		"jobvm/ebpf=0":            `labels: unknown key "ebpf"; did you mean "extras=no-ebpf"?` + seeKeys,
		"jobvm/docker-cache=off":  `labels: unknown key "docker-cache".` + seeKeys,
		"jobvm/no-cache=no":       `labels: unknown key "no-cache".` + seeKeys,
		"jobvm/stickysave=always": `labels: unknown key "stickysave"; did you mean "sticky-save=always" together with sticky=NAME?` + seeKeys,
		"jobvm/sticky-save=alwys": `labels: sticky-save must be success or always, got "alwys"; did you mean "sticky-save=always" together with sticky=NAME?` + seeKeys,
		// No guess: no near key, two near keys, or a near key with another meaning.
		"jobvm/foo=1":     `labels: unknown key "foo".` + seeKeys,
		"jobvm/zpu=1":     `labels: unknown key "zpu".` + seeKeys,
		"jobvm/time=60":   `labels: unknown key "time".` + seeKeys,
		"jobvm/pu=1":      `labels: unknown key "pu".` + seeKeys,
		"jobvm/arm=true":  `labels: unknown key "arm"; did you mean "arch"?` + seeKeys,
		"jobvm/runs-on=1": `labels: unknown key "runs-on".` + seeKeys,
		// Values.
		"jobvm/cpu=9999":                  `labels: cpu must be an integer from 1 to 416, got "9999".` + seeKeys,
		"jobvm/cpu=4vcpu":                 `labels: cpu must be an integer from 1 to 416, got "4vcpu"; did you mean "cpu=4"?` + seeKeys,
		"jobvm/ram=8GB":                   `labels: ram must be an integer from 1 to 12288, got "8GB", or auto (ram=auto); did you mean "ram=8"?` + seeKeys,
		"jobvm/disk=100gb":                `labels: disk must be a size in GB or one of [balanced standard ssd fast], got "100gb"; did you mean "disk=100"?` + seeKeys,
		"jobvm/disk=5gb":                  `labels: disk must be a size in GB or one of [balanced standard ssd fast], got "5gb".` + seeKeys,
		"jobvm/arch=arm":                  `labels: unknown arch "arm"; use arm64 or x64.` + seeKeys,
		"jobvm/spot=spot-frist":           `labels: spot must be true, false or one of [spot-first spot-only on-demand spot-short price-capacity], got "spot-frist"; did you mean "spot=spot-first"?` + seeKeys,
		"jobvm/ssh=ture":                  `labels: ssh must be true or false, got "ture"; did you mean "ssh=true"?` + seeKeys,
		"jobvm/isolation=strct":           `labels: isolation must be standard or strict, got "strct"; did you mean "isolation=strict"?` + seeKeys,
		"jobvm/gpu=a10":                   `labels: gpu must be one of [l4 t4 a100 a100-80gb h100], with an optional :count, got "a10".` + seeKeys,
		"jobvm/extras=docker":             `labels: unknown extra "docker"; did you mean docker-cache or docker-nosync?` + seeExtras,
		"jobvm/extras=tmpf":               `labels: unknown extra "tmpf"; did you mean "tmpfs"?` + seeExtras,
		"jobvm/extras=nope-at-all":        `labels: unknown extra "nope-at-all".` + seeExtras,
		"jobvm/extras=tmpfs,docker-cache": `labels: unknown extra "tmpfs,docker-cache"; put "+" between the names, not a comma.` + seeExtras,
		// The wrong character between the parts.
		"jobvm/cpu=4,ram=8":  `labels: cpu must be an integer from 1 to 416, got "4,ram=8"; put "/" between the parts, not a comma.` + seeKeys,
		"jobvm/cpu=4 ram=8":  `labels: cpu must be an integer from 1 to 416, got "4 ram=8"; put "/" between the parts, not a space.` + seeKeys,
		"jobvm/family=c4,c3": `labels: bad family "c4,c3" in "c4,c3"; put "+" between the names, not a comma.` + seeKeys,
		// No "=".
		"jobvm/4cpu":          `labels: part "4cpu" has no '='; did you mean "cpu=4"?` + seeKeys,
		"jobvm/cpu-4":         `labels: part "cpu-4" has no '='; did you mean "cpu=4"?` + seeKeys,
		"jobvm/cpu:4":         `labels: part "cpu:4" has no '='; did you mean "cpu=4"?` + seeKeys,
		"jobvm/arm64":         `labels: part "arm64" has no '='; did you mean "arch=arm64"?` + seeKeys,
		"jobvm/n2-standard-4": `labels: part "n2-standard-4" has no '='; did you mean "type=n2-standard-4"?` + seeKeys,
		"jobvm/tmpfs":         `labels: part "tmpfs" has no '='; did you mean "extras=tmpfs"?` + seeKeys,
		"jobvm/16gb":          `labels: part "16gb" has no '='; write key=value, for example cpu=4.` + seeKeys,
	} {
		_, err := Parse([]string{label})
		if err == nil || err.Error() != want {
			t.Errorf("%s\n got %v\nwant %s", label, err, want)
		}
	}
}
