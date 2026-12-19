// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jobvm/cli/provider"
)

// ErrConsoleOff tells that the controller does not serve the console:
// the Cloud Run service has no JOBVM_CONSOLE_TOKEN (Terraform
// enable_console = false).
var ErrConsoleOff = errors.New("the controller console is off: set enable_console = true in Terraform and apply")

// ConsoleAccess returns the base URL of the controller (the Cloud Run
// service URL, without /console) and the console token. The token comes
// from the secret that the service reads for JOBVM_CONSOLE_TOKEN. The
// caller must never print the token. jobvm optimize and jobvm mcp use it
// for the optimizer tool API (docs/optimize.md).
func ConsoleAccess(ctx context.Context, api API, o provider.DoctorOptions) (baseURL, token string, err error) {
	f := Discover(ctx, api, o)
	if f.Service == nil {
		return "", "", fmt.Errorf("controller service %s in %s: %w", f.ServiceName(), f.Region, f.ServiceErr)
	}
	baseURL = strings.TrimRight(f.Service.URI, "/")
	if baseURL == "" {
		return "", "", fmt.Errorf("controller service %s has no URL yet", f.ServiceName())
	}
	ref, ok := f.Secrets["JOBVM_CONSOLE_TOKEN"]
	if !ok {
		if f.Env["JOBVM_CONSOLE_TOKEN"] == "" {
			if u := f.ConsoleIAPURL(); u != "" {
				return "", "", fmt.Errorf("this install serves the console behind IAP (%s/console) with no console token: open it in a browser, or also set enable_console = true in Terraform for CLI access", u)
			}
			return "", "", ErrConsoleOff
		}
		// A plain env value (not the module): read the secret of the
		// module name anyway, never the env value of the service.
		ref = SecretRef{Secret: f.Name + "-console-token", Version: "latest"}
	}
	token, err = accessSecret(ctx, api, f.secretPath(ref), ref.Version)
	if err != nil {
		return "", "", fmt.Errorf("console token (secret %s): %w", ref.Secret, err)
	}
	if token == "" {
		return "", "", fmt.Errorf("console token (secret %s) is empty", ref.Secret)
	}
	return baseURL, token, nil
}
