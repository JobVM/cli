// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

//go:build jobvm_devkeys

package license

// devKeys are the test keys. Only a build with the Go build tag
// jobvm_devkeys has them (go build -tags jobvm_devkeys). Never use the
// tag for a release image or an install.
//
// "dev-0": its private key is the SHA-256 of a public text
// (license_test.go), so anyone can sign with it.
var devKeys = map[string]string{
	"dev-0": "Vm+qMgD5MhFCDkjH9fdcKH1rH1E40k7PNlDScrpx9cw=",
}
