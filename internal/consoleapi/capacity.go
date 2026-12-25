// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

// CapacityDoc is the data of the Capacity page and of capacity.json.
type CapacityDoc struct {
	// Advice is false when the install has no advice cache
	// (capacity_advice = false, or no machine type to ask about).
	Advice   bool             `json:"advice"`
	Updated  string           `json:"updated,omitempty"` // the end of the last refresh, RFC 3339
	Status   string           `json:"status,omitempty"`  // ok, partial, denied or error
	Error    string           `json:"error,omitempty"`   // the first error of the last refresh (no secret)
	Interval string           `json:"interval,omitempty"`
	MaxAge   string           `json:"max_age"`          // an older read is stale
	Prices   string           `json:"prices,omitempty"` // the date and source of the price catalog
	Own      OwnInfo          `json:"own"`
	Regions  []CapacityRegion `json:"regions"`
	Rows     []CapacityRow    `json:"rows"`
}

// OwnInfo tells where the "our data" columns come from.
type OwnInfo struct {
	Available bool   `json:"available"` // false: no event reader; the columns are left out
	Window    string `json:"window"`
	Read      string `json:"read,omitempty"` // the time of the read, RFC 3339
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated"` // the read of one event name stopped at MaxCapacityEvents
	// Other is the number of events for a region and machine type that
	// the cache does not have (for example a GPU type).
	Other int `json:"other_events"`
}

// CapacityRegion is one region of the map.
type CapacityRegion struct {
	Region string  `json:"region"`
	Best   float64 `json:"best_obtainability"` // of the fresh, offered rows
	Class  string  `json:"class"`
	Types  int     `json:"machine_types"`
}

// CapacityZone is one zone of a row.
type CapacityZone struct {
	Zone  string `json:"zone"`
	State string `json:"state"` // scored, absent or not_offered
	VMs   int    `json:"vms,omitempty"`
}

// CapacityRow is one region and machine type.
type CapacityRow struct {
	Region        string         `json:"region"`
	MachineType   string         `json:"machine_type"`
	Family        string         `json:"family,omitempty"`
	Class         string         `json:"class"`
	Obtainability float64        `json:"obtainability"`
	UptimeSec     int64          `json:"uptime_s,omitempty"`
	Read          string         `json:"read"` // the oldest call of the row, RFC 3339
	AgeSec        int64          `json:"age_s"`
	Stale         bool           `json:"stale"`
	Zones         []CapacityZone `json:"zones"`
	// The price catalog in USD per hour; 0: not known.
	SpotHour     float64 `json:"spot_usd_hour,omitempty"`
	OnDemandHour float64 `json:"on_demand_usd_hour,omitempty"`
	// Own is our data of the last 24 h; nil: not available.
	Own *OwnCounts `json:"own,omitempty"`
}

// OwnCounts are the decision events of one region and machine type.
type OwnCounts struct {
	LaunchFail  map[string]int `json:"launch_fail"` // per reason
	Fallback    map[string]int `json:"fallback"`    // per reason; the type of the VM that ran
	Preemptions int            `json:"preemptions"`
}
