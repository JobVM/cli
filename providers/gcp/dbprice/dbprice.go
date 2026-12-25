// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package dbprice has the Firestore list prices and the cost model of the
// console database. The generator
// controller/cmd/genprices writes data.go from the Cloud Billing Catalog API.
package dbprice

// Rate has the prices of Firestore Standard edition in one region, in USD: one
// document write, read and delete (the price of a delete is equal with and
// without a TTL policy), and one GiB of storage for a month. No
// free quota is in them.
type Rate struct {
	Write     float64 `json:"write"`
	Read      float64 `json:"read"`
	TTLDelete float64 `json:"ttl_delete"`
	GiBMonth  float64 `json:"gib_month"`
}

// For gives the prices of a region. false: the price data does not have it, or
// Firestore is not there.
func For(region string) (Rate, bool) {
	r, ok := rates[region]
	return r, ok
}

// Regions are the regions with a price.
func Regions() []string {
	out := make([]string, 0, len(rates))
	for r := range rates {
		out = append(out, r)
	}
	return out
}

// The model of one day with N jobs.
const (
	// WritesPerJob: the start of the VM, the start of the job, its end, and the
	// record of the cleanup with the cost.
	WritesPerJob = 4
	// FixedWrites are the hours, the state and the counts of the use.
	FixedWrites = 1200
	// Each write reads the record first, the close of the hour reads it again,
	// and the delete after its expiry reads it one time. A page also reads the jobs of the open hours, so its reads grow
	// with the jobs.
	readsPerJob = 6
	pageViews   = 200
	readsAView  = 40
	jobsAView   = 40   // a view reads the jobs of a day divided by this number
	fixedReads  = 1200 // also the search for expired items
	// bytesPerJob: 60 bytes for each of 400 days (insights_days), and a record of
	// 3 KB for 3 days. So the storage is that of an install after 400 days.
	bytesPerJob = 400*60 + 3*3000
	days        = 30
)

// Day is the expected use of one day.
func Day(jobs int) (writes, reads int64) {
	n := int64(jobs)
	return WritesPerJob*n + FixedWrites, readsPerJob*n + pageViews*(readsAView+n/jobsAView) + fixedReads
}

// Month is the expected cost of 30 days with a number of jobs each day.
func (r Rate) Month(jobs int) float64 {
	w, rd := Day(jobs)
	return days*(float64(w)*r.Write+float64(rd)*r.Read+float64(jobs)*r.TTLDelete) + float64(jobs)*bytesPerJob/(1<<30)*r.GiBMonth
}

// Use is the cost of a number of operations.
func (r Rate) Use(writes, reads int64) float64 {
	return float64(writes)*r.Write + float64(reads)*r.Read
}

// MaxMonth is the largest cost of the operations of 30 days with a daily limit
// of the writes. The limit of the reads is two times that of the writes, and
// each written item is deleted one time.
func (r Rate) MaxMonth(dailyWrites int64) float64 {
	return days * (r.Use(dailyWrites, 2*dailyWrites) + float64(dailyWrites)*r.TTLDelete)
}
