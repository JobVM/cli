// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import (
	"strings"
	"testing"
)

func TestParseWindows(t *testing.T) {
	tests := []struct {
		name   string
		labels []string
		image  string
	}{
		{"jobvm os key", []string{"jobvm/os=windows/cpu=4"}, ""},
		{"jobvm os key, other case and short form", []string{"jobvm", "OS=Win"}, ""},
		{"jobvm with arch x64", []string{"jobvm/os=windows/arch=x64"}, ""},
		{"jobvm with a RunsOn image id", []string{"jobvm/image=windows25-base-x64"}, "windows25-base-x64"},
		{"RunsOn base image", []string{"runs-on=1/image=windows25-base-x64"}, "windows25-base-x64"},
		{"RunsOn full image", []string{"runs-on=1/image=windows25-full-x64/family=m8i"}, "windows25-full-x64"},
		{"RunsOn os key", []string{"runs-on=1/os=windows/cpu=2"}, ""},
		{"RunsOn same os", []string{"runs-on=1/os=windows/image=windows25-base-x64"}, "windows25-base-x64"},
	}
	for _, tc := range tests {
		s, err := Parse(tc.labels)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !s.IsWindows() || s.OS != OSWindows || s.Arch != "x64" || s.Image != tc.image {
			t.Errorf("%s: os %q arch %q image %q", tc.name, s.OS, s.Arch, s.Image)
		}
	}
	for _, l := range [][]string{{"jobvm"}, {"jobvm/os=linux"}, {"jobvm/image=ubuntu24-full-x64"}, {"runs-on=1/cpu=2"}} {
		if s, err := Parse(l); err != nil || s.IsWindows() || s.OS != "" {
			t.Errorf("%v: os %q, err %v", l, s.OS, err)
		}
	}
}

func TestParseWindowsErrors(t *testing.T) {
	tests := []struct {
		labels []string
		msg    string
	}{
		{[]string{"jobvm/os=windows/arch=arm64"}, "os=windows needs arch=x64; Google Cloud has no Windows image for Arm (arm64)"},
		{[]string{"jobvm/arch=arm64/os=windows"}, "os=windows needs arch=x64"},
		{[]string{"runs-on=1/os=windows/family=m8g"}, "os=windows needs arch=x64"},
		{[]string{"jobvm/os=macos"}, `os must be linux or windows, got "macos"`},
		{[]string{"jobvm/os=linux/image=windows25-base-x64"}, "image windows25-base-x64 is for os windows, but the job asks for os=linux"},
		{[]string{"jobvm/image=windows25-base-x64/os=linux"}, "image windows25-base-x64 is for os windows, but the job asks for os=linux"},
		{[]string{"jobvm/os=windows/image=ubuntu24-full-x64"}, "image ubuntu24-full-x64 is for os linux, but the job asks for os=windows"},
		{[]string{"jobvm/os=windows/sticky=deps"}, "os=windows does not support sticky= yet"},
		{[]string{"jobvm/os=windows/sticky-save=always"}, "os=windows does not support sticky-save= yet"},
		{[]string{"jobvm/os=windows/extras=tmpfs"}, "os=windows does not support extras=tmpfs yet"},
		{[]string{"jobvm/os=windows/gpu=l4"}, "os=windows does not support gpu= yet"},
	}
	for _, tc := range tests {
		_, err := Parse(tc.labels)
		if err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%v: err %v, want %q", tc.labels, err, tc.msg)
		}
	}
}
