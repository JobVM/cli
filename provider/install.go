// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"regexp"
	"strings"
)

// Several JobVM installs can run in one cloud project. Each install has an
// install ID: the sanitized Terraform variable "name" (JOBVM_INSTALL). The
// controller puts the label LabelInstall=ID on each VM, disk, snapshot and
// warm pool VM that it creates. Each list query of the controller keeps
// only the resources with its own install ID.
//
// The upgrade rule: a resource without the label LabelInstall belongs to
// the install DefaultInstall ("jobvm"). Older controllers did not set the
// label, and the first install in a project has the default name. So the
// default install continues to see and clean up its old VMs. An install
// with another name does not see unlabeled resources.

const (
	// LabelInstall is the label key of the install ID.
	LabelInstall = "jobvm-install"
	// DefaultInstall is the install ID of the default Terraform name.
	DefaultInstall = "jobvm"
	// InstallMaxLen is the length limit of an install ID. The GCE limit
	// of 30 characters for a service account ID minus "-controller"
	// makes the Terraform name 19 characters at most. A VM name is
	// ID + "-" + job ID (19 digits at most) + "-sticky-a9", which is
	// 49 characters at most. The GCE limit is 63.
	InstallMaxLen = 19
)

var installBad = regexp.MustCompile(`[^a-z0-9-]+`)

// InstallID makes the install ID from an install name. The ID is a valid
// GCE label value and a valid start of a GCE resource name: lowercase
// letters, digits and "-", the first character a letter. An empty name, or
// a name without letters or digits, gives DefaultInstall.
func InstallID(name string) string {
	s := installBad.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-")
	if len(s) > InstallMaxLen {
		s = s[:InstallMaxLen]
	}
	s = strings.Trim(s, "-")
	if s == "" {
		return DefaultInstall
	}
	if s[0] < 'a' || s[0] > 'z' {
		s = "j" + s
		if len(s) > InstallMaxLen {
			s = strings.TrimRight(s[:InstallMaxLen], "-")
		}
	}
	return s
}

// InstallOf returns the install ID of a resource from its labels. A
// resource without the label belongs to DefaultInstall (the upgrade rule).
func InstallOf(labels map[string]string) string {
	if v := labels[LabelInstall]; v != "" {
		return v
	}
	return DefaultInstall
}

// SameInstall tells if a resource with these labels belongs to the install
// with the ID install. An empty install means DefaultInstall.
func SameInstall(labels map[string]string, install string) bool {
	if install == "" {
		install = DefaultInstall
	}
	return InstallOf(labels) == install
}
