// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package optimizewire

// ChangedFact is one value that is different between the jobs of two periods.
// It is no proof that this value made the jobs slower or faster.
type ChangedFact struct {
	What   string `json:"what"` // for example: Machine type
	Before string `json:"before"`
	Now    string `json:"now"`
}
