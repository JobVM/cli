// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.ebpf-metrics: the host label and the series cap of the eBPF network
// metrics (Terraform ebpf_metric_hosts and ebpf_max_net_series;
// docs/ebpf.md, "Output"). The controller adds the plugin flags
// -metric-hosts and -max-net-series only when they are not the default,
// because a plugin older than 2026-11-28 stops at an unknown flag.
//
// Reads (only with a value that is not the default): one images.get for
// each default runner image (JOBVM_IMAGE_X64, JOBVM_IMAGE_ARM64). The
// check uses the creation time of the image. It does not read the
// plugin version in the image.
//
// PASS: the defaults (group, 200). WARN: raw (one series for each host
// name: more series in Cloud Monitoring, and the dashboards of the
// release use jobvm.dest_group), a value that is not valid, or a flag
// that is not the default with an image from before 2026-11-28.

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"strconv"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// ebpfFlagsSince is the first day of the plugin with -metric-hosts and
// -max-net-series.
var ebpfFlagsSince = time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)

// defaultMaxNetSeries is the plugin default of -max-net-series.
const defaultMaxNetSeries = 200

func (c *Checker) ebpfMetrics(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	hosts := strings.ToLower(strings.TrimSpace(c.F.Get("JOBVM_EBPF_METRIC_HOSTS", "group")))
	seriesText := strings.TrimSpace(c.F.Get("JOBVM_EBPF_MAX_NET_SERIES", strconv.Itoa(defaultMaxNetSeries)))
	r := pass("ebpf_metric_hosts = %s, ebpf_max_net_series = %s", hosts, seriesText)
	var warns []string
	fix := ""
	worse := func(f, line string) {
		r.Status = core.Worse(r.Status, provider.Warn)
		warns = append(warns, line)
		r.Items = append(r.Items, core.FactItem(provider.Low, line))
		r.Steps = core.AddStep(r.Steps, f)
		if fix == "" {
			fix = f
		}
	}
	flags := false // a flag that is not the default goes to the plugin
	switch hosts {
	case "group":
		r.Details = append(r.Details, "host label: jobvm.dest_group (8 destination groups and other)")
	case "raw":
		flags = true
		series, _ := strconv.Atoi(seriesText)
		if series < 1 {
			series = defaultMaxNetSeries
		}
		worse(docsurl.Links("move the dashboards and alerts to jobvm.dest_group, then set ebpf_metric_hosts = \"group\" and terraform apply (docs/ebpf.md, Output)"),
			fmt.Sprintf("ebpf_metric_hosts = raw: one metric series for each host name and address, up to %d series for each job; this gives more series in Cloud Monitoring, and the dashboards of the release use jobvm.dest_group", series))
	default:
		worse("set ebpf_metric_hosts to group or raw", fmt.Sprintf("JOBVM_EBPF_METRIC_HOSTS %q is not group or raw (read as group)", hosts))
	}
	switch n, err := strconv.Atoi(seriesText); {
	case err != nil || n < 1 || n > 20000:
		worse("set ebpf_max_net_series to a whole number from 1 to 20000", fmt.Sprintf("JOBVM_EBPF_MAX_NET_SERIES %q is not 1 to 20000 (read as %d)", seriesText, defaultMaxNetSeries))
	case n != defaultMaxNetSeries:
		flags = true
		r.Details = append(r.Details, fmt.Sprintf("series cap: %d for each job (default %d); the series after the cap go to the series \"other\"", n, defaultMaxNetSeries))
	}
	if flags {
		for _, x := range []struct{ arch, env string }{{"x64", "JOBVM_IMAGE_X64"}, {"arm64", "JOBVM_IMAGE_ARM64"}} {
			ref := c.F.Get(x.env, "")
			if ref == "" {
				continue
			}
			var im image
			if err := c.API.Get(ctx, computeAPI+imagePath(ref), &im); err != nil {
				r.Details = append(r.Details, r.ReadErrors.Line(fmt.Sprintf("%s image %s: %s", x.arch, lastPart(ref), core.Trunc(err.Error(), 80))))
				continue
			}
			if !im.CreationTimestamp.IsZero() && im.CreationTimestamp.Before(ebpfFlagsSince) {
				worse("build the runner images again (a plugin from 2026-11-28 or newer), or set ebpf_metric_hosts = \"group\" and ebpf_max_net_series = 200",
					fmt.Sprintf("the %s image %s is from %s: its eBPF plugin is older than the flags -metric-hosts and -max-net-series and stops at the start", x.arch, im.Name, im.CreationTimestamp.Format("2006-01-02")))
			}
		}
	}
	if len(warns) > 0 {
		r.Reason = strings.Join(warns, "; ")
		r.Fix = fix
	}
	return r
}
