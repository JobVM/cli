// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.profile-export: the opt-in export of the CPU and off-CPU profiles
// to a backend of the customer (Terraform ebpf_profile_export;
// docs/ebpf.md, "Profile export"). Only an install with the export has
// this check. The plugin reads the headers from the Secret Manager secret
// of auth_secret with the runner identity at its start. Terraform grants
// the read right, but the operator makes the secret and its versions.
//
// Reads (only with auth_secret): the list of the enabled versions of the
// secret and the IAM policy of the secret. The check never reads a
// secret value, and it shows the scheme and the host of the endpoint
// only.
//
// PASS: the secret has an enabled version, and the runner can read it
// (or no auth_secret). WARN: an http endpoint (the profiles go without
// TLS), or a protocol that is not otlp or pyroscope. FAIL: the secret
// has no enabled version, or the runner service account cannot read it.

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

func (c *Checker) profileExport(ctx context.Context) provider.Result {
	proto := strings.ToLower(strings.TrimSpace(c.F.Get("JOBVM_EBPF_PROFILE_EXPORT", "")))
	endpoint := c.F.Get("JOBVM_EBPF_PROFILE_ENDPOINT", "")
	host, scheme := "(not valid)", ""
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		host, scheme = u.Host, u.Scheme
	}
	r := pass("profiles go to %s://%s (%s)", scheme, host, proto)
	r.Details = []string{"function names and file names of the job processes leave the project"}
	var warns []string
	worse := func(st provider.Status, fix, line string) {
		if core.Worse(r.Status, st) != r.Status {
			r.Fix = fix
		}
		r.Status = core.Worse(r.Status, st)
		warns = append(warns, line)
		r.Items = append(r.Items, core.FactItem(core.SeverityOf(st), line))
		r.Steps = core.AddStep(r.Steps, fix)
	}
	if proto != "otlp" && proto != "pyroscope" {
		worse(provider.Warn, "set ebpf_profile_export.protocol to otlp or pyroscope", fmt.Sprintf("protocol %q is not otlp or pyroscope", proto))
	}
	switch scheme {
	case "https":
	case "http":
		worse(provider.Warn, "use an https endpoint in ebpf_profile_export.endpoint", "the endpoint uses http: the profiles and the headers go without TLS")
	default:
		worse(provider.Warn, "set ebpf_profile_export.endpoint to an http or https URL", "the endpoint is not an http or https URL")
	}
	secret := strings.TrimSuffix(c.F.Get("JOBVM_EBPF_PROFILE_SECRET", ""), "/versions/latest")
	if secret == "" {
		r.Details = append(r.Details, "no auth_secret: the plugin sends no headers")
	} else {
		name := lastPart(secret)
		var vs struct {
			Versions []struct {
				Name string `json:"name"`
			} `json:"versions"`
		}
		switch err := c.API.Get(ctx, secretsAPI+secret+"/versions?filter=state:ENABLED&pageSize=100", &vs); {
		case IsNotFound(err):
			worse(provider.Fail, "gcloud secrets create "+name+" --data-file=- (the headers in the OTEL_EXPORTER_OTLP_HEADERS format)",
				fmt.Sprintf("the secret %s of auth_secret does not exist", name))
		case err != nil:
			r.Details = append(r.Details, r.ReadErrors.Line("list the versions of "+name+": "+core.Trunc(err.Error(), 80)))
		case len(vs.Versions) == 0:
			worse(provider.Fail, "gcloud secrets versions add "+name+" --data-file=- (the headers in the OTEL_EXPORTER_OTLP_HEADERS format)",
				fmt.Sprintf("the secret %s has no enabled version: the plugin cannot read the headers", name))
		default:
			r.Details = append(r.Details, fmt.Sprintf("auth_secret %s: %d enabled versions (the values are not read)", name, len(vs.Versions)))
		}
		var p policy
		runner := c.F.RunnerSA()
		if err := c.API.Post(ctx, secretsAPI+secret+":getIamPolicy", map[string]any{}, &p); err != nil {
			if !IsNotFound(err) {
				r.Details = append(r.Details, r.ReadErrors.Line("IAM policy of "+name+": "+core.Trunc(err.Error(), 80)))
			}
		} else if !hasRole(p.roles("serviceAccount:"+runner), "roles/secretmanager.secretAccessor") {
			worse(provider.Fail, "terraform apply (ebpf_profiling.tf grants roles/secretmanager.secretAccessor on the secret to the runner)",
				fmt.Sprintf("the runner service account cannot read the secret %s: the plugin sends no headers", name))
		}
		r.Details = append(r.Details, "in the standard isolation, job code has the runner identity and can read the secret (isolation = \"strict\" stops this)")
	}
	if len(warns) > 0 {
		r.Reason = strings.Join(warns, "; ")
	}
	return r
}
