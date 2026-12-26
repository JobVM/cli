// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/jobvm/cli/provider"
)

// ErrConsoleOff tells that the controller does not serve the console:
// the Cloud Run service has no JOBVM_CONSOLE_TOKEN (Terraform
// enable_console = false).
var ErrConsoleOff = errors.New("the controller console is off: set enable_console = true in Terraform and apply")

// ConsolePage returns the address of the console and how to sign in, or
// "" when the console is off. It never reads the token.
func (f *Facts) ConsolePage() (page, signIn string) {
	if u := f.ConsoleIAPURL(); u != "" {
		return u + "/console", "with your Google account (console_iap_members in main.tf)"
	}
	if f.Service == nil || f.Service.URI == "" {
		return "", ""
	}
	secret := f.ConsoleSecret()
	if secret == "" {
		return "", ""
	}
	return strings.TrimRight(f.Service.URI, "/") + "/console", "with a passkey, or with the token of the secret " + secret
}

// ConsoleSecret is the name of the secret with the console token. "": the
// console has no token.
func (f *Facts) ConsoleSecret() string {
	secret := f.Secrets["JOBVM_CONSOLE_TOKEN"].Secret
	if secret == "" {
		if f.Env["JOBVM_CONSOLE_TOKEN"] == "" {
			return ""
		}
		secret = f.Name + "-console-token"
	}
	return secret[strings.LastIndex(secret, "/")+1:]
}

// ConsoleAccess returns the base URL of the controller (the Cloud Run
// service URL, without /console) and the console token. The token comes
// from the secret that the service reads for JOBVM_CONSOLE_TOKEN. The
// caller must never print the token. jobvm optimize and jobvm mcp use it
// for the optimizer tool API (docs/optimize.md).
func ConsoleAccess(ctx context.Context, api API, o provider.DoctorOptions) (baseURL, token string, err error) {
	return ConsoleAccessAt(ctx, api, o, "")
}

// ErrOtherConsole tells that an address is not an address of the controller.
var ErrOtherConsole = errors.New("the address is not an address of the controller of this install")

var consoleHostRE = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]+)?$`)

// httpsAddress is https://HOST of an address in one form: small letters and no
// port 443. "": it is not https, or it has a user, a path or a query.
func httpsAddress(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || !consoleHostRE.MatchString(u.Host) || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return "https://" + strings.TrimSuffix(strings.ToLower(u.Host), ":443")
}

// ConsoleAccessAt is ConsoleAccess for the address want; "": the usual one. The
// token goes only to an address that the Cloud Run service itself gives, or to a
// host that the service names in JOBVM_CONSOLE_HOSTS (a custom domain). Another
// address is ErrOtherConsole.
func ConsoleAccessAt(ctx context.Context, api API, o provider.DoctorOptions, want string) (baseURL, token string, err error) {
	// The service and the secret of the module are read at the same time. The
	// token counts only when the service names this secret.
	usual := SecretRef{Secret: o.Name + "-console-token", Version: "latest"}
	usualPath := (&Facts{Project: o.Project}).secretPath(usual)
	var early string
	var earlyErr error
	done := make(chan struct{})
	ectx, stop := context.WithCancel(ctx)
	defer func() { stop(); <-done }()
	go func() {
		defer close(done)
		early, earlyErr = accessSecret(ectx, api, usualPath, usual.Version)
	}()
	f := Discover(ctx, api, o)
	if f.Service == nil {
		return "", "", fmt.Errorf("controller service %s in %s: %w", f.ServiceName(), f.Region, f.ServiceErr)
	}
	baseURL = strings.TrimRight(f.Service.URI, "/")
	if baseURL == "" {
		return "", "", fmt.Errorf("controller service %s has no URL yet", f.ServiceName())
	}
	if want != "" {
		own := f.URLs()
		for _, h := range strings.Split(f.Env["JOBVM_CONSOLE_HOSTS"], ",") {
			// Only a host name: no scheme, path, user or wildcard.
			if h = strings.TrimSpace(h); consoleHostRE.MatchString(h) {
				own = append(own, "https://"+h)
			}
		}
		addr := httpsAddress(want)
		if addr == "" || !slices.ContainsFunc(own, func(u string) bool { return httpsAddress(u) == addr }) {
			return "", "", ErrOtherConsole
		}
		baseURL = addr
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
		ref = usual
	}
	if f.secretPath(ref) == usualPath && (ref.Version == "" || ref.Version == usual.Version) {
		<-done
		token, err = early, earlyErr
	} else {
		token, err = accessSecret(ctx, api, f.secretPath(ref), ref.Version)
	}
	if err != nil {
		return "", "", fmt.Errorf("console token (secret %s): %w", ref.Secret, err)
	}
	if token == "" {
		return "", "", fmt.Errorf("console token (secret %s) is empty", ref.Secret)
	}
	return baseURL, token, nil
}
