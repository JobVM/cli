// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

import (
	"strings"

	"github.com/jobvm/cli/providers/gcp/machine"
)

// gpuSKU: GPU label value -> GPU SKU name in the catalog.
var gpuSKU = map[string]string{
	"l4":        "Nvidia L4 GPU",
	"a100":      "Nvidia Tesla A100 GPU",
	"a100-80gb": "Nvidia Tesla A100 80GB GPU",
	"h100":      "Nvidia H100 80GB GPU",
}

// extraGPUTypes are GPU machine types that the old price table had and
// that the machine package does not use for gpu= labels. A job gets them
// with type=. Source: "gcloud compute machine-types list", us-central1.
var extraGPUTypes = []GPUType{
	{Name: "a3-megagpu-8g", Family: "a3plus", GPU: "Nvidia H100 80GB Plus GPU", CPU: 208, GB: 1872, GPUs: 8},
	{Name: "a3-ultragpu-8g", Family: "a3ultra", GPU: "H200 141GB GPU", CPU: 224, GB: 2952, GPUs: 8},
}

// GPUTypes returns the GPU machine types to price: the types of the
// machine package and extraGPUTypes. The core and memory SKU family is the
// first part of the type name ("g2", "a2", "a3").
func GPUTypes() []GPUType {
	var out []GPUType
	for _, t := range machine.GPUMachineTypes() {
		sku, ok := gpuSKU[t.Kind]
		if !ok {
			continue
		}
		fam, _, _ := strings.Cut(t.Name, "-")
		out = append(out, GPUType{Name: t.Name, Family: fam, GPU: sku, CPU: t.CPU, GB: t.GB, GPUs: t.GPUs})
	}
	return append(out, extraGPUTypes...)
}
