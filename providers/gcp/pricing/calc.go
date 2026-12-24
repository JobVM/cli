// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/jobvm/cli/providers/gcp/machine"
)

//go:embed calc/calc.html
var calcHTML string

//go:embed calc/calc.js
var calcJS string

// CalcFamily is the family data of the calculator.
type CalcFamily struct {
	Arch       string             `json:"arch"`
	CPUs       []int              `json:"cpus"`
	Ratios     map[string]float64 `json:"ratios"`
	Custom     bool               `json:"custom"`
	CustomCPUs []int              `json:"customCpus"`
	GBMin      float64            `json:"gbMin"`
	GBMax      float64            `json:"gbMax"`
	Hyperdisk  bool               `json:"hyperdisk"`
}

// CalcRun has the request-based Cloud Run prices of a region.
type CalcRun struct {
	Tier   int     `json:"tier"`
	ReqCPU float64 `json:"reqCPU"`
	ReqGB  float64 `json:"reqGB"`
	JobCPU float64 `json:"jobCPU"`
	JobGB  float64 `json:"jobGB"`
}

// CalcRegion has the prices of a region: rates {vCPU, GB, spot vCPU, spot
// GB}, custom rates {vCPU, GB, ext GB, spot vCPU, spot GB, spot ext GB},
// boot disks per GiB-hour (Book.disk: Hyperdisk with its default
// performance).
type CalcRegion struct {
	Rates  map[string][4]float64 `json:"rates"`
	Custom map[string][6]float64 `json:"custom"`
	Disk   map[string]float64    `json:"disk"`
	Run    *CalcRun              `json:"run,omitempty"`
	// Shared: shared-core type -> {on-demand, spot} per hour.
	Shared map[string][2]float64 `json:"shared"`
}

// CalcShared describes a shared-core type.
type CalcShared struct {
	Name  string  `json:"name"`
	VCPUs int     `json:"vcpus"`
	GB    float64 `json:"gb"`
}

// CalcData is the data that the calculator page embeds.
type CalcData struct {
	Date       string                `json:"date"`
	Source     string                `json:"source"`
	Consts     map[string]float64    `json:"consts"`
	Families   map[string]CalcFamily `json:"families"`
	Regions    map[string]CalcRegion `json:"regions"`
	RunRequest float64               `json:"runRequest"`
	Shared     []CalcShared          `json:"shared"`
}

// MaxCustomCPU is the largest vCPU count that the calculator checks for
// custom types.
const MaxCustomCPU = 128

// NewCalcData makes the calculator data of the JobVM families from a book.
func NewCalcData(b *Book) CalcData {
	d := CalcData{Date: b.Date, Source: b.Source, RunRequest: b.RunRequest,
		Consts: map[string]float64{"startSec": StartSec, "minBillSec": MinBillSec, "bootDiskGB": BootDiskGB,
			"runRequestOverheadSec": RunRequestOverheadSec, "runStartStopSec": RunStartStopSec,
			"runJobOverheadSec": RunJobOverheadSec, "runMinBillSec": RunMinBillSec},
		Families: map[string]CalcFamily{}, Regions: map[string]CalcRegion{}}
	for _, t := range SharedCoreTypes {
		d.Shared = append(d.Shared, CalcShared{t.Name, t.VCPUs, t.GB})
	}
	for _, name := range machine.FamilyNames() {
		f, _ := machine.Lookup(name)
		cf := CalcFamily{Arch: f.Arch, CPUs: f.CPUs, Ratios: f.Ratios, Custom: f.Custom, CustomCPUs: []int{},
			GBMin: f.CustomGB[0], GBMax: f.CustomGB[1], Hyperdisk: f.Hyperdisk}
		if f.Custom {
			for c := 1; c <= MaxCustomCPU; c++ {
				if machine.CustomCPU(name, c) {
					cf.CustomCPUs = append(cf.CustomCPUs, c)
				}
			}
		}
		d.Families[name] = cf
	}
	for r, fr := range b.Families {
		cr := CalcRegion{Rates: map[string][4]float64{}, Custom: map[string][6]float64{}, Disk: map[string]float64{},
			Shared: map[string][2]float64{}}
		for _, t := range SharedCoreTypes {
			if v, ok := b.Types[r][t.Name]; ok {
				cr.Shared[t.Name] = [2]float64{v.OnDemand, v.Spot}
			}
		}
		for name := range d.Families {
			if v, ok := fr[name]; ok {
				cr.Rates[name] = [4]float64{v.CPU, v.GB, v.SpotCPU, v.SpotGB}
			}
			if v, ok := b.Custom[r][name]; ok && d.Families[name].Custom {
				cr.Custom[name] = [6]float64{v.CPU, v.GB, v.ExtGB, v.SpotCPU, v.SpotGB, v.SpotExtGB}
			}
		}
		if len(cr.Rates) == 0 {
			continue
		}
		for _, t := range []string{"pd-balanced", "hyperdisk-balanced"} {
			if _, ok := b.Disks[r][t]; ok {
				cr.Disk[t] = b.disk(r, t)
			}
		}
		if rr, ok := b.Run[r]; ok && rr.RequestCPU > 0 {
			cr.Run = &CalcRun{Tier: rr.Tier, ReqCPU: rr.RequestCPU, ReqGB: rr.RequestGB, JobCPU: rr.JobCPU, JobGB: rr.JobGB}
		}
		d.Regions[r] = cr
	}
	return d
}

// WriteCalculator writes the self-contained calculator page.
func WriteCalculator(w io.Writer, b *Book) error {
	data, err := json.Marshal(NewCalcData(b))
	if err != nil {
		return err
	}
	if strings.Contains(string(data), "</") {
		return fmt.Errorf("calculator data contains \"</\"")
	}
	page := strings.Replace(calcHTML, "/*DATA*/null", string(data), 1)
	page = strings.Replace(page, "/*CALC*/", calcJS, 1)
	_, err = io.WriteString(w, page)
	return err
}
