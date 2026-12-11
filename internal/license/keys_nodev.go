// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

//go:build !jobvm_devkeys

package license

// devKeys is empty in a normal build, so the build refuses each "dev-"
// key ID. keys_devkeys.go has the test keys.
var devKeys map[string]string
