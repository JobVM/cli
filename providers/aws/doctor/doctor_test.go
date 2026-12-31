// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/aws/doctor"
)

type fakeAPI struct {
	identity  doctor.Identity
	idErr     error
	zones     []string
	zonesErr  error
	quotas    map[string]float64
	quotaErr  error
	roles     map[string]doctor.RoleInfo
	fn        doctor.FunctionInfo
	queue     doctor.QueueInfo
	schedules map[string]doctor.ScheduleInfo
	rules     map[string]doctor.EventRuleInfo
	buckets   map[string]doctor.BucketInfo
	images    map[string]doctor.ImageInfo
	templates map[string]doctor.LaunchTemplateInfo
	instances []doctor.InstanceInfo
	secret    *doctor.SecretInfo
	secretErr error
	secretIDs []string
}

func healthyAPI() *fakeAPI {
	return &fakeAPI{
		identity: doctor.Identity{Account: "123456789012", ARN: "arn:aws:iam::123456789012:role/admin"},
		zones:    []string{"us-east-1a", "us-east-1b", "us-east-1c"},
		quotas: map[string]float64{
			doctor.QuotaStandardOnDemand: 64,
			doctor.QuotaStandardSpot:     64,
			doctor.QuotaGVTOnDemand:      8,
			doctor.QuotaGVTSpot:          8,
		},
		roles: map[string]doctor.RoleInfo{
			doctor.SpotServiceLinkedRole: {Exists: true},
		},
		fn: doctor.FunctionInfo{
			Exists:      true,
			State:       "Active",
			FunctionURL: "https://example.lambda-url.us-east-1.on.aws/",
			Env:         map[string]string{"JOBVM_ALLOWED_OWNERS": "acme", "JOBVM_RUNNER_SCOPE": "org", "JOBVM_AWS_SEAL_KEY_SECRET": "arn:aws:secretsmanager:us-east-1:123456789012:secret:jobvm/seal-key-AbCdEf"},
		},
		queue: doctor.QueueInfo{Exists: true, Visible: 1, OldestAgeSeconds: 5, DLQVisible: 0, HasRedrivePolicy: true},
		schedules: map[string]doctor.ScheduleInfo{
			"jobvm-janitor": {Exists: true, State: "ENABLED"},
			"jobvm-lost-vm": {Exists: true, State: "ENABLED"},
		},
		rules: map[string]doctor.EventRuleInfo{
			"jobvm-spot-warning": {Exists: true, State: "ENABLED", TargetARNs: []string{"arn:aws:sqs:us-east-1:123456789012:jobvm-tasks"}},
			"jobvm-state-change": {Exists: true, State: "ENABLED", TargetARNs: []string{"arn:aws:sqs:us-east-1:123456789012:jobvm-tasks"}},
		},
		buckets: map[string]doctor.BucketInfo{
			"jobvm-state-123456789012-us-east-1": {Exists: true, PublicBlocked: true, Versioned: false, ItemLifecycleDays: 3},
		},
		images: map[string]doctor.ImageInfo{
			"/jobvm/jobvm/image/default/x64":   {ParamExists: true, Value: "ami-0123456789abcdef0", AMIExists: true, Arch: "x86_64"},
			"/jobvm/jobvm/image/default/arm64": {ParamExists: true, Value: "ami-0123456789abcdef1", AMIExists: true, Arch: "arm64"},
		},
		templates: map[string]doctor.LaunchTemplateInfo{
			"jobvm-x64":   {Exists: true, ID: "lt-1", IMDSTokens: "required", IMDSHopLimit: 1, ShutdownBehavior: "terminate"},
			"jobvm-arm64": {Exists: true, ID: "lt-2", IMDSTokens: "required", IMDSHopLimit: 1, ShutdownBehavior: "terminate"},
		},
	}
}

func (f *fakeAPI) CallerIdentity(context.Context) (doctor.Identity, error) {
	return f.identity, f.idErr
}
func (f *fakeAPI) AvailabilityZones(context.Context, string) ([]string, error) {
	return f.zones, f.zonesErr
}
func (f *fakeAPI) ServiceQuota(_ context.Context, _, code string) (float64, error) {
	return f.quotas[code], f.quotaErr
}
func (f *fakeAPI) Role(_ context.Context, name string) (doctor.RoleInfo, error) {
	return f.roles[name], nil
}
func (f *fakeAPI) Function(context.Context, string) (doctor.FunctionInfo, error) { return f.fn, nil }
func (f *fakeAPI) Queue(context.Context, string) (doctor.QueueInfo, error)       { return f.queue, nil }
func (f *fakeAPI) Schedule(_ context.Context, name string) (doctor.ScheduleInfo, error) {
	return f.schedules[name], nil
}
func (f *fakeAPI) EventRule(_ context.Context, name string) (doctor.EventRuleInfo, error) {
	return f.rules[name], nil
}
func (f *fakeAPI) Bucket(_ context.Context, name string) (doctor.BucketInfo, error) {
	return f.buckets[name], nil
}
func (f *fakeAPI) Secret(_ context.Context, id string) (doctor.SecretInfo, error) {
	f.secretIDs = append(f.secretIDs, id)
	if f.secret != nil {
		return *f.secret, f.secretErr
	}
	return doctor.SecretInfo{Exists: true}, f.secretErr
}
func (f *fakeAPI) ImageParameter(_ context.Context, name string) (doctor.ImageInfo, error) {
	return f.images[name], nil
}
func (f *fakeAPI) LaunchTemplate(_ context.Context, name string) (doctor.LaunchTemplateInfo, error) {
	return f.templates[name], nil
}
func (f *fakeAPI) ListRunnerInstances(context.Context, string) ([]doctor.InstanceInfo, error) {
	return f.instances, nil
}

func runMap(checks []provider.Check) map[string]provider.Result {
	out := map[string]provider.Result{}
	for _, ch := range checks {
		out[ch.ID] = ch.Run(context.Background())
	}
	return out
}

func TestRegistrationAndPreviewGate(t *testing.T) {
	ctx := context.Background()
	d, err := provider.NewDoctor("aws")
	if err != nil {
		t.Fatal(err)
	}
	doc := &doctor.Doctor{Getenv: func(string) string { return "" }}
	if _, err := doc.Preflight(ctx, provider.DoctorOptions{}); !errors.Is(err, doctor.ErrPreviewDisabled) {
		t.Fatalf("preflight without opt-in: want ErrPreviewDisabled, got %v", err)
	}
	if _, _, err := doc.Discover(ctx, provider.DoctorOptions{}); !errors.Is(err, doctor.ErrPreviewDisabled) {
		t.Fatalf("discover without opt-in: want ErrPreviewDisabled, got %v", err)
	}
	if _, ok := d.(provider.Preflighter); !ok {
		t.Fatal("registered aws doctor must implement Preflighter")
	}
	// Offline preview mode skips live checks without calling AWS.
	off := &doctor.Doctor{Getenv: func(k string) string {
		if k == doctor.EnvPreview {
			return "true"
		}
		return ""
	}}
	pre, err := off.Preflight(ctx, provider.DoctorOptions{Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	for id, res := range runMap(pre) {
		if res.Status != provider.Skip {
			t.Errorf("offline %s: want SKIP, got %s (%s)", id, res.Status, res.Reason)
		}
	}
}

func TestHealthyChecksAndIDs(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	d := &doctor.Doctor{API: healthyAPI(), Now: func() time.Time { return now }}
	opts := provider.DoctorOptions{Name: "jobvm", Region: "us-east-1", Params: map[string]string{"max-vms": "10", "vm-cpus": "2"}}

	pre, err := d.Preflight(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	preRe := regexp.MustCompile(`^pre\.aws\.[a-z0-9_]+$`)
	for _, ch := range pre {
		if !preRe.MatchString(ch.ID) {
			t.Errorf("bad preflight check ID: %s", ch.ID)
		}
		if core.StageOf(ch.ID) != core.Preflight {
			t.Errorf("%s stage = %s, want preflight", ch.ID, core.StageOf(ch.ID))
		}
	}
	pr := runMap(pre)
	for _, id := range []string{"pre.aws.credentials", "pre.aws.region", "pre.aws.vcpu_quota", "pre.aws.spot_slr"} {
		if pr[id].Status != provider.Pass {
			t.Errorf("%s: want PASS, got %+v", id, pr[id])
		}
	}
	if pr["pre.aws.gpu_quota"].Status != provider.Skip || pr["pre.aws.terraform"].Status != provider.Skip {
		t.Errorf("optional preflight checks should skip: gpu=%+v tf=%+v", pr["pre.aws.gpu_quota"], pr["pre.aws.terraform"])
	}

	inst, dep, err := d.Discover(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if inst.Provider != "aws" || inst.ControllerURL == "" || len(inst.Owners) != 1 || inst.Owners[0] != "acme" {
		t.Fatalf("unexpected install: %+v", inst)
	}
	depRe := regexp.MustCompile(`^aws\.[a-z0-9_]+$`)
	for _, ch := range dep {
		if !depRe.MatchString(ch.ID) {
			t.Errorf("bad deployed check ID: %s", ch.ID)
		}
		if core.StageOf(ch.ID) != core.Deployed {
			t.Errorf("%s stage = %s, want deployed", ch.ID, core.StageOf(ch.ID))
		}
	}
	for id, res := range runMap(dep) {
		if res.Status != provider.Pass {
			t.Errorf("%s: want PASS, got %+v", id, res)
		}
	}
}

func TestFailureAndWarningCases(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	f := healthyAPI()
	f.idErr = errors.New("no credentials")
	f.zones = []string{"us-east-1a"}
	f.quotas[doctor.QuotaStandardOnDemand] = 5
	f.quotas[doctor.QuotaStandardSpot] = 5
	f.quotas[doctor.QuotaGVTOnDemand] = 0
	f.quotas[doctor.QuotaGVTSpot] = 0
	f.roles[doctor.SpotServiceLinkedRole] = doctor.RoleInfo{Exists: false}
	f.roles["jobvm-runner"] = doctor.RoleInfo{Exists: true, AllowedActions: []string{"s3:GetObject", "ec2:CreateTags", "events:PutEvents"}}
	zero := 0
	f.fn.ReservedConcurrency = &zero
	f.queue.DLQVisible = 3
	f.schedules["jobvm-janitor"] = doctor.ScheduleInfo{Exists: true, State: "DISABLED"}
	f.rules["jobvm-spot-warning"] = doctor.EventRuleInfo{Exists: true, State: "ENABLED"}
	f.buckets["jobvm-state-123456789012-us-east-1"] = doctor.BucketInfo{Exists: true, PublicBlocked: true, Versioned: true, ItemLifecycleDays: 3}
	f.images["/jobvm/jobvm/image/default/x64"] = doctor.ImageInfo{ParamExists: true, Value: "UNSET"}
	f.images["/jobvm/jobvm/image/default/arm64"] = doctor.ImageInfo{ParamExists: true, Value: "ami-1", AMIExists: true, Arch: "x86_64"}
	f.templates["jobvm-x64"] = doctor.LaunchTemplateInfo{Exists: true, IMDSTokens: "optional", IMDSHopLimit: 2}
	f.instances = []doctor.InstanceInfo{{ID: "i-old", State: "running", LaunchedAt: now.Add(-10 * time.Hour)}}

	d := &doctor.Doctor{API: f, Now: func() time.Time { return now }}
	opts := provider.DoctorOptions{Project: "123456789012", Region: "us-east-1", Params: map[string]string{"gpu": "t4"}}
	pre, _ := d.Preflight(ctx, opts)
	pr := runMap(pre)
	for _, id := range []string{"pre.aws.credentials", "pre.aws.region", "pre.aws.vcpu_quota", "pre.aws.gpu_quota", "pre.aws.spot_slr"} {
		if pr[id].Status != provider.Fail {
			t.Errorf("%s: want FAIL, got %+v", id, pr[id])
		}
	}
	if !strings.Contains(pr["pre.aws.vcpu_quota"].Fix, "two 2-vCPU jobs") {
		t.Errorf("vcpu_quota fix should mention two 2-vCPU jobs: %q", pr["pre.aws.vcpu_quota"].Fix)
	}

	_, dep, _ := d.Discover(ctx, opts)
	dr := runMap(dep)
	for id, want := range map[string]provider.Status{
		"aws.lambda":      provider.Fail,
		"aws.queues":      provider.Warn,
		"aws.scheduler":   provider.Fail,
		"aws.events":      provider.Fail,
		"aws.state":       provider.Warn,
		"aws.images":      provider.Fail,
		"aws.runner_role": provider.Fail,
		"aws.imds":        provider.Fail,
		"aws.vms":         provider.Warn,
	} {
		if dr[id].Status != want {
			t.Errorf("%s: want %s, got %+v", id, want, dr[id])
		}
	}
}

func TestNoSecretsInResultsOrTFState(t *testing.T) {
	dir := t.TempDir()
	const secret = "TOP-SECRET-VALUE-DO-NOT-PRINT"
	state := `{"outputs":{"enabled":{"value":true,"sensitive":false},"controller_url":{"value":"https://ctl.example.invalid","sensitive":false},"webhook_secret":{"value":"` + secret + `","sensitive":true}}}`
	if err := os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &doctor.Doctor{
		API: healthyAPI(),
		Getenv: func(k string) string {
			if k == "AWS_SECRET_ACCESS_KEY" {
				return secret
			}
			return ""
		},
	}
	opts := provider.DoctorOptions{Region: "us-east-1", TerraformDir: dir}
	pre, err := d.Preflight(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	inst, dep, err := d.Discover(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	all := append(core.Run(context.Background(), pre, 2, time.Second), core.Run(context.Background(), dep, 2, time.Second)...)
	raw, _ := json.Marshal(all)
	instRaw, _ := json.Marshal(inst)
	if strings.Contains(string(raw), secret) || strings.Contains(string(instRaw), secret) {
		t.Fatal("secret value leaked into doctor result or install metadata")
	}
	pr := runMap(pre)
	if pr["pre.aws.terraform"].Status != provider.Pass {
		t.Fatalf("pre.aws.terraform = %+v", pr["pre.aws.terraform"])
	}
	if err := os.WriteFile(filepath.Join(dir, ".terraform.tfstate.lock.info"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	pre2, _ := d.Preflight(context.Background(), opts)
	if runMap(pre2)["pre.aws.terraform"].Status != provider.Fail {
		t.Fatal("locked terraform state: want FAIL")
	}
}

func TestRunnerRoleWildcardForbiddenActions(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		actions []string
		want    provider.Status
	}{
		{"exact_safe", []string{"s3:GetObject", "ec2:DescribeInstances"}, provider.Pass},
		{"wildcard_safe", []string{"ec2:Describe*"}, provider.Pass},
		{"wildcard_ec2_create", []string{"ec2:Create*"}, provider.Fail},
		{"question_events", []string{"events:Put?vents"}, provider.Fail},
		{"wildcard_ssm", []string{"ssm:*Parameter"}, provider.Fail},
		{"star", []string{"*"}, provider.Fail},
		{"service_star", []string{"cloudtrail:*"}, provider.Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := healthyAPI()
			f.roles["jobvm-runner"] = doctor.RoleInfo{Exists: true, AllowedActions: tc.actions}
			d := &doctor.Doctor{API: f}
			_, dep, err := d.Discover(ctx, provider.DoctorOptions{Region: "us-east-1"})
			if err != nil {
				t.Fatal(err)
			}
			got := runMap(dep)["aws.runner_role"]
			if got.Status != tc.want {
				t.Fatalf("actions %v: want %s, got %+v", tc.actions, tc.want, got)
			}
		})
	}
}
