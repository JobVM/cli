// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"time"
)

// The records of the customer project (D10 of
// docs/research/data-instrumentation-2026-11.md, docs/project-records.md):
// the free metrics of the cloud for the NAT gateways and the VM disks of
// the install, and the role recommendations of the cloud for the runner
// service accounts. A hosted runner product cannot read these records,
// because they are in the project of the customer.

// ErrRecordsDenied tells that the cloud refused a read because the
// controller identity has no permission (GCP: monitoring.timeSeries.list
// or recommender.iamPolicyRecommendations.list), or because the API is
// off in the project.
var ErrRecordsDenied = errors.New("project records: permission denied")

// RecordsQuery asks for the metrics of one interval.
type RecordsQuery struct {
	Start, End time.Time
	// Prefix is the start of the VM names of the install ("jobvm-"). The
	// VM disk metrics name the boot disk by the VM name.
	Prefix string
	// Gateways are the NAT gateway names to read in all regions (the
	// install name). The gateways that the VMs of the install used are
	// read also.
	Gateways []string
}

// NATGateway is the record of one NAT gateway in the interval.
type NATGateway struct {
	Region  string
	Gateway string
	// DroppedNoPorts is the count of sent packets that the gateway
	// dropped because a VM had no free NAT port or address
	// (reason OUT_OF_RESOURCES).
	DroppedNoPorts int64
	// DroppedConflict is the count of sent packets that the gateway
	// dropped for the reason ENDPOINT_INDEPENDENCE_CONFLICT.
	DroppedConflict int64
	// AllocFailed tells that the gateway failed to give NAT addresses or
	// ports to a VM in the interval (nat_allocation_failed).
	AllocFailed bool
	// PortUsageMax is the largest count of connections from one VM to one
	// endpoint (IP and port) in the interval.
	PortUsageMax int64
}

// VMRecord is the record of one VM of the install in the interval. A
// zero value is not known.
type VMRecord struct {
	Name string
	Zone string
	// The NAT records of the VM: the dropped sent packets for lack of
	// ports, the gateway, and the largest port use to one endpoint.
	NATDroppedNoPorts int64
	NATGateway        string
	NATPortUsageMax   int64
	// The boot disk: the storage type, the peak operations and bytes in
	// one second (the larger of read and write), and the provisioned
	// limits. The cloud gives the provisioned limits only for some disk
	// types (GCP: Hyperdisk).
	DiskType       string
	DiskPeakOps    int64
	DiskPeakBytes  int64
	DiskLimitOps   int64
	DiskLimitBytes int64
}

// RecordsResult is the answer of one read.
type RecordsResult struct {
	Gateways []NATGateway
	VMs      []VMRecord
	// Series is the count of time series that the read returned (the
	// cloud bills reads by the series).
	Series int
	Calls  int
}

// RoleRecommendation is one recommendation of the cloud to remove or to
// replace a role of a member (GCP: google.iam.policy.Recommender).
type RoleRecommendation struct {
	ID          string // the last part of the recommendation name
	Member      string // "serviceAccount:EMAIL"
	Subtype     string // REMOVE_ROLE, REPLACE_ROLE, ...
	RemovedRole string
	AddedRoles  []string
	Description string
	Priority    string
	Refreshed   time.Time
	// ObservationDays is the minimum observation period of the
	// recommendation (0: not given).
	ObservationDays int
}

// ProjectRecorder reads the records of the project. A missing permission
// gives an error that wraps ErrRecordsDenied.
type ProjectRecorder interface {
	ProjectRecords(ctx context.Context, q RecordsQuery) (RecordsResult, error)
	// RoleRecommendations returns the active recommendations of the
	// project for the members.
	RoleRecommendations(ctx context.Context, members []string) ([]RoleRecommendation, error)
}
