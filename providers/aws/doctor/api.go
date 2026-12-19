// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package doctor implements the preview AWS checks for the jobvm CLI.
//
// All calls are read-only. No check puts a secret value or a sensitive
// Terraform output into a provider.Result. Without an injected API client,
// every live AWS check returns SKIP and never calls AWS.
package doctor

import (
	"context"
	"errors"
	"time"
)

// ErrNoClient reports that no live AWS API client is attached in this preview build.
var ErrNoClient = errors.New("AWS API client is not connected in preview (no AWS call made)")

// ErrPreviewDisabled reports that the preview AWS doctor was invoked without
// opting in via JOBVM_AWS_PREVIEW=true.
var ErrPreviewDisabled = errors.New("aws doctor is in preview and off by default; set JOBVM_AWS_PREVIEW=true to opt in")

// API is the narrow read-only AWS surface used by the preflight and deployed checks.
type API interface {
	CallerIdentity(ctx context.Context) (Identity, error)
	AvailabilityZones(ctx context.Context, region string) ([]string, error)
	ServiceQuota(ctx context.Context, serviceCode, quotaCode string) (float64, error)
	Role(ctx context.Context, roleName string) (RoleInfo, error)
	Function(ctx context.Context, name string) (FunctionInfo, error)
	Queue(ctx context.Context, nameOrURL string) (QueueInfo, error)
	Schedule(ctx context.Context, name string) (ScheduleInfo, error)
	EventRule(ctx context.Context, name string) (EventRuleInfo, error)
	Bucket(ctx context.Context, name string) (BucketInfo, error)
	Secret(ctx context.Context, id string) (SecretInfo, error)
	ImageParameter(ctx context.Context, name string) (ImageInfo, error)
	LaunchTemplate(ctx context.Context, name string) (LaunchTemplateInfo, error)
	ListRunnerInstances(ctx context.Context, install string) ([]InstanceInfo, error)
}

// Identity is the result of STS GetCallerIdentity (never contains credentials).
type Identity struct {
	Account string
	ARN     string
	UserID  string
}

// RoleInfo describes an IAM role and the allowed actions of its attached/inline policies.
type RoleInfo struct {
	Exists         bool
	ARN            string
	AllowedActions []string
}

// FunctionInfo describes the controller Lambda function.
type FunctionInfo struct {
	Exists              bool
	State               string // Active, Pending, Failed
	FunctionURL         string
	ReservedConcurrency *int // nil means unreserved
	Env                 map[string]string
}

// QueueInfo describes an SQS task queue and its dead-letter queue.
type QueueInfo struct {
	Exists           bool
	URL              string
	Visible          int
	OldestAgeSeconds int
	DLQVisible       int
	HasRedrivePolicy bool
}

// ScheduleInfo describes an EventBridge Scheduler schedule.
type ScheduleInfo struct {
	Exists bool
	State  string // ENABLED or DISABLED
}

// EventRuleInfo describes an EventBridge rule and its target ARNs.
type EventRuleInfo struct {
	Exists     bool
	State      string // ENABLED or DISABLED
	TargetARNs []string
}

// BucketInfo describes the safety settings of an S3 bucket.
type BucketInfo struct {
	Exists            bool
	PublicBlocked     bool
	Versioned         bool
	ItemLifecycleDays int // 0 means no state/items/ expiration rule
}

// SecretInfo describes a Secrets Manager secret. It never has the value of
// the secret: the transport must not call GetSecretValue.
type SecretInfo struct {
	Exists  bool
	Deleted bool // scheduled for deletion
}

// ImageInfo describes an SSM image alias parameter and its resolved AMI.
type ImageInfo struct {
	ParamExists bool
	Value       string // for example "ami-..." or "UNSET"
	AMIExists   bool
	Arch        string // "x86_64" or "arm64"
}

// LaunchTemplateInfo describes the default version of an EC2 launch template.
type LaunchTemplateInfo struct {
	Exists           bool
	ID               string
	IMDSTokens       string // "required" or "optional"
	IMDSHopLimit     int
	ShutdownBehavior string // "terminate" or "stop"
}

// InstanceInfo describes one non-terminated EC2 runner instance.
type InstanceInfo struct {
	ID         string
	Name       string
	Zone       string
	State      string // pending, running, stopping, shutting-down, stopped
	LaunchedAt time.Time
}

// Offline is an API where every call returns ErrNoClient. A live transport
// embeds it for the calls it does not implement, so those checks SKIP.
var Offline API = offlineAPI{}

type offlineAPI struct{}

func (offlineAPI) CallerIdentity(context.Context) (Identity, error) { return Identity{}, ErrNoClient }
func (offlineAPI) AvailabilityZones(context.Context, string) ([]string, error) {
	return nil, ErrNoClient
}
func (offlineAPI) ServiceQuota(context.Context, string, string) (float64, error) {
	return 0, ErrNoClient
}
func (offlineAPI) Role(context.Context, string) (RoleInfo, error) { return RoleInfo{}, ErrNoClient }
func (offlineAPI) Function(context.Context, string) (FunctionInfo, error) {
	return FunctionInfo{}, ErrNoClient
}
func (offlineAPI) Queue(context.Context, string) (QueueInfo, error) { return QueueInfo{}, ErrNoClient }
func (offlineAPI) Schedule(context.Context, string) (ScheduleInfo, error) {
	return ScheduleInfo{}, ErrNoClient
}
func (offlineAPI) EventRule(context.Context, string) (EventRuleInfo, error) {
	return EventRuleInfo{}, ErrNoClient
}
func (offlineAPI) Bucket(context.Context, string) (BucketInfo, error) {
	return BucketInfo{}, ErrNoClient
}
func (offlineAPI) Secret(context.Context, string) (SecretInfo, error) {
	return SecretInfo{}, ErrNoClient
}
func (offlineAPI) ImageParameter(context.Context, string) (ImageInfo, error) {
	return ImageInfo{}, ErrNoClient
}
func (offlineAPI) LaunchTemplate(context.Context, string) (LaunchTemplateInfo, error) {
	return LaunchTemplateInfo{}, ErrNoClient
}
func (offlineAPI) ListRunnerInstances(context.Context, string) ([]InstanceInfo, error) {
	return nil, ErrNoClient
}
