// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/provider"
)

const (
	// Name is the provider name for jobvm doctor --provider.
	Name = "aws"
	// EnvPreview enables the preview AWS doctor checks when set to "true".
	EnvPreview = "JOBVM_AWS_PREVIEW"
	// DefaultRegion is used when --region, JOBVM_REGION and AWS_REGION are empty.
	DefaultRegion = "us-east-1"
	// SpotServiceLinkedRole is the IAM role EC2 requires to launch Spot instances.
	SpotServiceLinkedRole = "AWSServiceRoleForEC2Spot"

	// AWS Service Quotas codes for EC2 vCPU limits.
	QuotaStandardOnDemand = "L-1216C47A"
	QuotaStandardSpot     = "L-34B43A08"
	QuotaGVTOnDemand      = "L-DB2E81BA"
	QuotaGVTSpot          = "L-3819A6DF"

	// defaultNewAccountVCPU is the default Standard vCPU limit on a new AWS account.
	defaultNewAccountVCPU = 5
)

// LiveAPI, when set, builds the read-only AWS API for a region. A build with
// the tag jobvm_awsdoctor sets it (cmd/jobvm). It is nil in the default CLI,
// so the checks that need AWS return SKIP and make no call.
var LiveAPI func(ctx context.Context, region string) (API, error)

func init() {
	provider.RegisterDoctor(Name, func() provider.Doctor { return &Doctor{} })
}

// Doctor implements provider.Doctor and provider.Preflighter for AWS (preview).
type Doctor struct {
	API     API
	Getenv  func(string) string // nil: os.Getenv
	Now     func() time.Time    // nil: time.Now
	Preview bool                // true opts in without JOBVM_AWS_PREVIEW
}

var (
	_ provider.Doctor      = (*Doctor)(nil)
	_ provider.Preflighter = (*Doctor)(nil)
)

func (d *Doctor) env(k string) string {
	if d.Getenv != nil {
		return strings.TrimSpace(d.Getenv(k))
	}
	return strings.TrimSpace(os.Getenv(k))
}

func (d *Doctor) enabled() bool {
	return d.Preview || d.API != nil || strings.EqualFold(d.env(EnvPreview), "true")
}

func (d *Doctor) newChecker(ctx context.Context, o provider.DoctorOptions) (*checker, error) {
	if !d.enabled() {
		return nil, ErrPreviewDisabled
	}
	name := o.Name
	if name == "" {
		name = provider.DefaultInstall
	}
	region := o.Region
	if region == "" {
		region = d.env("AWS_REGION")
	}
	if region == "" {
		region = d.env("AWS_DEFAULT_REGION")
	}
	if region == "" {
		region = DefaultRegion
	}
	api := d.API
	if api == nil && LiveAPI != nil {
		la, err := LiveAPI(ctx, region)
		if err != nil {
			return nil, fmt.Errorf("aws doctor: %w", err)
		}
		api = la
	}
	if api == nil {
		api = offlineAPI{}
	}
	nowFn := d.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	c := &checker{
		api:    api,
		opts:   o,
		name:   provider.InstallID(name),
		region: region,
		now:    nowFn,
	}
	if o.TerraformDir != "" {
		c.tfOutputs, c.tfLocked, c.tfErr = readTFState(o.TerraformDir)
	}
	return c, nil
}

// Preflight implements provider.Preflighter (stage preflight).
func (d *Doctor) Preflight(ctx context.Context, o provider.DoctorOptions) ([]provider.Check, error) {
	c, err := d.newChecker(ctx, o)
	if err != nil {
		return nil, err
	}
	return []provider.Check{
		{ID: "pre.aws.credentials", Title: "AWS caller identity (STS)", Run: c.credentials},
		{ID: "pre.aws.region", Title: "Region has at least 2 availability zones", Run: c.regionZones},
		{ID: "pre.aws.vcpu_quota", Title: "Standard On-Demand and Spot vCPU quotas", Run: c.vcpuQuota},
		{ID: "pre.aws.gpu_quota", Title: "G and VT GPU vCPU quotas (only for GPU fleets)", Run: c.gpuQuota},
		{ID: "pre.aws.spot_slr", Title: "EC2 Spot service-linked role exists", Run: c.spotSLR},
		{ID: "pre.aws.terraform", Title: "Local Terraform state (optional)", Run: c.terraformState},
	}, nil
}

// Discover implements provider.Doctor (stage deployed and later).
func (d *Doctor) Discover(ctx context.Context, o provider.DoctorOptions) (*provider.Install, []provider.Check, error) {
	c, err := d.newChecker(ctx, o)
	if err != nil {
		return nil, nil, err
	}
	inst := &provider.Install{
		Provider: Name,
		Name:     c.name,
	}
	if u := c.tfOutputs["controller_url"]; u != "" {
		inst.ControllerURL = u
		inst.ServiceURLs = []string{u}
	}
	if fn, ferr := c.api.Function(ctx, c.functionName()); ferr == nil && fn.Exists {
		if fn.FunctionURL != "" {
			inst.ControllerURL = fn.FunctionURL
			inst.ServiceURLs = []string{fn.FunctionURL}
		}
		if scope := fn.Env["JOBVM_RUNNER_SCOPE"]; scope != "" {
			inst.RunnerScope = scope
		}
		if owners := fn.Env["JOBVM_ALLOWED_OWNERS"]; owners != "" {
			for _, p := range strings.Split(owners, ",") {
				if p = strings.TrimSpace(p); p != "" {
					inst.Owners = append(inst.Owners, p)
				}
			}
		}
		inst.GitHubHost = fn.Env["JOBVM_GITHUB_HOST"]
		inst.RunnerVersion = fn.Env["JOBVM_RUNNER_VERSION"]
		inst.Env = fn.Env["JOBVM_ENV"]
	}
	checks := []provider.Check{
		{ID: "aws.lambda", Title: "Controller Lambda function and URL", Run: c.lambda},
		{ID: "aws.queues", Title: "SQS task queue and dead-letter queue", Run: c.queues},
		{ID: "aws.scheduler", Title: "EventBridge Scheduler janitor and lost VM ticks", Run: c.scheduler},
		{ID: "aws.events", Title: "EventBridge spot warning and state-change rules", Run: c.events},
		{ID: "aws.state", Title: "State S3 bucket safety and lifecycle", Run: c.stateBucket},
		{ID: "aws.seal_key", Title: "Seal key secret exists (value is never read)", Run: c.sealKey},
		{ID: "aws.images", Title: "SSM runner image parameters and AMIs", Run: c.images},
		{ID: "aws.runner_role", Title: "Runner IAM role has no forbidden EC2 or event actions", Run: c.runnerRole},
		{ID: "aws.imds", Title: "Launch templates require IMDSv2 (hop limit 1)", Run: c.imds},
		{ID: "aws.quota", Title: "EC2 vCPU quotas cover planned peak concurrency", Run: c.vcpuQuota},
		{ID: "aws.vms", Title: "EC2 runner instances of this install", Run: c.vms},
	}
	return inst, checks, nil
}

type checker struct {
	api       API
	opts      provider.DoctorOptions
	name      string
	region    string
	now       func() time.Time
	tfOutputs map[string]string
	tfLocked  bool
	tfErr     error
}

func pass(format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Pass, Reason: fmt.Sprintf(format, a...)}
}

func warn(fix, format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Warn, Reason: fmt.Sprintf(format, a...), Fix: fix}
}

func fail(fix, format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Fail, Reason: fmt.Sprintf(format, a...), Fix: fix}
}

func skip(format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Skip, Reason: fmt.Sprintf(format, a...)}
}

func (c *checker) paramInt(k string, def int) int {
	if s := strings.TrimSpace(c.opts.Params[k]); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	return def
}

func (c *checker) functionName() string {
	if s := c.tfOutputs["controller_function_name"]; s != "" {
		return s
	}
	return c.name + "-controller"
}

func (c *checker) queueTarget() string {
	if s := c.tfOutputs["tasks_queue_url"]; s != "" {
		return s
	}
	return c.name + "-tasks"
}

func (c *checker) stateBucketName(account string) string {
	if s := c.tfOutputs["state_bucket"]; s != "" {
		return s
	}
	if account == "" {
		account = c.opts.Project
	}
	if account == "" {
		return ""
	}
	return fmt.Sprintf("%s-state-%s-%s", c.name, account, c.region)
}

func (c *checker) credentials(ctx context.Context) provider.Result {
	id, err := c.api.CallerIdentity(ctx)
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return fail("configure AWS credentials (for example aws sso login or AWS_PROFILE); never paste a key",
			"STS GetCallerIdentity failed: %v", err)
	}
	if id.Account == "" {
		return fail("configure AWS credentials", "STS GetCallerIdentity returned an empty account ID")
	}
	r := pass("authenticated to account %s", id.Account)
	if id.ARN != "" {
		r.Details = []string{"arn: " + id.ARN}
	}
	return r
}

func (c *checker) regionZones(ctx context.Context) provider.Result {
	zones, err := c.api.AvailabilityZones(ctx, c.region)
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return fail("check EC2 permissions (ec2:DescribeAvailabilityZones) and --region",
			"describe zones in %s: %v", c.region, err)
	}
	if len(zones) < 2 {
		return fail("choose an AWS region with at least 2 availability zones",
			"region %s has only %d availability zone(s)", c.region, len(zones))
	}
	r := pass("region %s has %d availability zones", c.region, len(zones))
	r.Details = []string{"zones: " + strings.Join(zones, ", ")}
	return r
}

func (c *checker) vcpuQuota(ctx context.Context) provider.Result {
	need := c.paramInt("max-vms", 10) * c.paramInt("vm-cpus", 2)
	od, err := c.api.ServiceQuota(ctx, "ec2", QuotaStandardOnDemand)
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return warn("grant servicequotas:GetServiceQuota or check EC2 vCPU quotas in the AWS console",
			"read on-demand quota %s: %v", QuotaStandardOnDemand, err)
	}
	spot, err := c.api.ServiceQuota(ctx, "ec2", QuotaStandardSpot)
	if err != nil {
		return warn("grant servicequotas:GetServiceQuota or check EC2 Spot vCPU quotas in the AWS console",
			"read spot quota %s: %v", QuotaStandardSpot, err)
	}
	details := []string{
		fmt.Sprintf("on-demand (%s): %.0f vCPUs", QuotaStandardOnDemand, od),
		fmt.Sprintf("spot (%s): %.0f vCPUs", QuotaStandardSpot, spot),
		fmt.Sprintf("planned peak: %d vCPUs", need),
	}
	if od <= defaultNewAccountVCPU || spot <= defaultNewAccountVCPU {
		r := fail("request a Service Quotas increase for "+QuotaStandardOnDemand+" and "+QuotaStandardSpot+" (the default 5 vCPUs fits only two 2-vCPU jobs)",
			"vCPU quota is at the new-account default (on-demand %.0f, spot %.0f; 5 vCPUs is two 2-vCPU jobs)", od, spot)
		r.Details = details
		return r
	}
	if int(od) < need || int(spot) < need {
		r := warn("request a Service Quotas increase for "+QuotaStandardOnDemand+" and "+QuotaStandardSpot,
			"vCPU quota (on-demand %.0f, spot %.0f) is below planned peak (%d vCPUs)", od, spot, need)
		r.Details = details
		return r
	}
	r := pass("vCPU quotas cover %d vCPUs (on-demand %.0f, spot %.0f)", need, od, spot)
	r.Details = details
	return r
}

func (c *checker) gpuQuota(ctx context.Context) provider.Result {
	if strings.TrimSpace(c.opts.Params["gpu"]) == "" {
		return skip("no GPU fleet requested (set param gpu to check)")
	}
	od, err := c.api.ServiceQuota(ctx, "ec2", QuotaGVTOnDemand)
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return warn("grant servicequotas:GetServiceQuota", "read GPU on-demand quota %s: %v", QuotaGVTOnDemand, err)
	}
	spot, err := c.api.ServiceQuota(ctx, "ec2", QuotaGVTSpot)
	if err != nil {
		return warn("grant servicequotas:GetServiceQuota", "read GPU spot quota %s: %v", QuotaGVTSpot, err)
	}
	if od <= 0 && spot <= 0 {
		return fail("request a Service Quotas increase for "+QuotaGVTOnDemand+" or "+QuotaGVTSpot+" (default is 0)",
			"G and VT GPU vCPU quotas are 0 (on-demand %.0f, spot %.0f)", od, spot)
	}
	return pass("G and VT GPU quotas: on-demand %.0f, spot %.0f vCPUs", od, spot)
}

func (c *checker) spotSLR(ctx context.Context) provider.Result {
	role, err := c.api.Role(ctx, SpotServiceLinkedRole)
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return warn("grant iam:GetRole for "+SpotServiceLinkedRole, "check %s: %v", SpotServiceLinkedRole, err)
	}
	if !role.Exists {
		return fail("aws iam create-service-linked-role --aws-service-name spot.amazonaws.com",
			"service-linked role %s does not exist", SpotServiceLinkedRole)
	}
	return pass("service-linked role %s exists", SpotServiceLinkedRole)
}

func (c *checker) terraformState(context.Context) provider.Result {
	if c.opts.TerraformDir == "" {
		return skip("no --tf folder given")
	}
	if c.tfLocked {
		return fail("wait for the active Terraform run to finish, or remove the stale lock",
			".terraform.tfstate.lock.info exists in %s", c.opts.TerraformDir)
	}
	if c.tfErr != nil {
		if errors.Is(c.tfErr, os.ErrNotExist) {
			return skip("no terraform.tfstate in %s yet", c.opts.TerraformDir)
		}
		return warn("pass the folder that holds terraform.tfstate", "read terraform.tfstate: %v", c.tfErr)
	}
	if c.tfOutputs["enabled"] == "false" {
		return warn("set enable_aws_preview = true before applying", "terraform.tfstate has enabled = false")
	}
	return pass("terraform.tfstate readable (%d non-sensitive outputs)", len(c.tfOutputs))
}

func (c *checker) lambda(ctx context.Context) provider.Result {
	fn, err := c.api.Function(ctx, c.functionName())
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return fail("apply the AWS Terraform module and check lambda:GetFunction permissions",
			"read Lambda %s: %v", c.functionName(), err)
	}
	if !fn.Exists {
		return fail("set controller_image_uri and apply the AWS Terraform module",
			"Lambda function %s does not exist", c.functionName())
	}
	if fn.State != "" && fn.State != "Active" {
		return fail("inspect CloudWatch logs for "+c.functionName(),
			"Lambda function %s is in state %s", c.functionName(), fn.State)
	}
	if fn.ReservedConcurrency != nil && *fn.ReservedConcurrency == 0 {
		return fail("raise lambda_reserved_concurrency above 0 (or -1 for unreserved)",
			"Lambda function %s has reserved concurrency 0 (throttled)", c.functionName())
	}
	if fn.FunctionURL == "" {
		return warn("apply the AWS Terraform module to configure the Lambda function URL",
			"Lambda function %s has no function URL", c.functionName())
	}
	return pass("Lambda function %s is active", c.functionName())
}

func (c *checker) queues(ctx context.Context) provider.Result {
	q, err := c.api.Queue(ctx, c.queueTarget())
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return fail("apply the AWS Terraform module and check sqs:GetQueueAttributes permissions",
			"read SQS queue: %v", err)
	}
	if !q.Exists {
		return fail("apply the AWS Terraform module", "SQS task queue %s does not exist", c.name+"-tasks")
	}
	if q.DLQVisible > 0 {
		return warn("inspect failed task messages in "+c.name+"-tasks-dlq and the controller log",
			"dead-letter queue has %d message(s) (main queue depth %d)", q.DLQVisible, q.Visible)
	}
	if q.OldestAgeSeconds > 600 {
		return warn("check controller Lambda errors and concurrency",
			"oldest SQS task message is %ds old (depth %d)", q.OldestAgeSeconds, q.Visible)
	}
	return pass("SQS queue depth %d, DLQ 0, oldest %ds", q.Visible, q.OldestAgeSeconds)
}

func (c *checker) scheduler(ctx context.Context) provider.Result {
	var problems []string
	for _, sname := range []string{c.name + "-janitor", c.name + "-lost-vm"} {
		sc, err := c.api.Schedule(ctx, sname)
		if errors.Is(err, ErrNoClient) {
			return skip("%v", err)
		}
		if err != nil {
			return fail("check scheduler:GetSchedule permissions", "read schedule %s: %v", sname, err)
		}
		if !sc.Exists {
			problems = append(problems, sname+": missing")
		} else if sc.State != "ENABLED" {
			problems = append(problems, fmt.Sprintf("%s: state %s", sname, sc.State))
		}
	}
	if len(problems) > 0 {
		r := fail("apply the AWS Terraform module", "%d scheduler tick(s) not enabled", len(problems))
		r.Details = problems
		return r
	}
	return pass("janitor and lost-vm schedules are enabled")
}

func (c *checker) events(ctx context.Context) provider.Result {
	var problems []string
	for _, rname := range []string{c.name + "-spot-warning", c.name + "-state-change"} {
		rule, err := c.api.EventRule(ctx, rname)
		if errors.Is(err, ErrNoClient) {
			return skip("%v", err)
		}
		if err != nil {
			return fail("check events:DescribeRule permissions", "read EventBridge rule %s: %v", rname, err)
		}
		switch {
		case !rule.Exists:
			problems = append(problems, rname+": missing")
		case rule.State != "ENABLED":
			problems = append(problems, fmt.Sprintf("%s: state %s", rname, rule.State))
		case len(rule.TargetARNs) == 0:
			problems = append(problems, rname+": no target attached")
		}
	}
	if len(problems) > 0 {
		r := fail("apply the AWS Terraform module", "%d EventBridge rule(s) misconfigured", len(problems))
		r.Details = problems
		return r
	}
	return pass("spot-warning and state-change rules are enabled with targets")
}

func (c *checker) stateBucket(ctx context.Context) provider.Result {
	account := c.opts.Project
	if c.tfOutputs["state_bucket"] == "" && account == "" {
		if id, err := c.api.CallerIdentity(ctx); err == nil {
			account = id.Account
		} else if errors.Is(err, ErrNoClient) {
			return skip("%v", err)
		}
	}
	bucket := c.stateBucketName(account)
	if bucket == "" {
		return skip("state bucket name unknown (pass --tf or --project ACCOUNT_ID)")
	}
	info, err := c.api.Bucket(ctx, bucket)
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return fail("check S3 permissions on "+bucket, "read state bucket %s: %v", bucket, err)
	}
	if !info.Exists {
		return fail("apply the AWS Terraform module", "state bucket %s does not exist", bucket)
	}
	if !info.PublicBlocked {
		return fail("enable all four S3 Block Public Access flags on "+bucket,
			"state bucket %s does not block all public access", bucket)
	}
	if info.Versioned {
		return warn("disable versioning on the state bucket so expired item keys do not leave delete markers",
			"state bucket %s has versioning enabled", bucket)
	}
	if info.ItemLifecycleDays <= 0 {
		return warn("add a lifecycle rule expiring state/items/ after 3 days",
			"state bucket %s has no state/items/ expiration rule", bucket)
	}
	return pass("state bucket %s blocks public access, is unversioned, expires items in %dd", bucket, info.ItemLifecycleDays)
}

func (c *checker) sealKey(ctx context.Context) provider.Result {
	fn, err := c.api.Function(ctx, c.functionName())
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil || !fn.Exists {
		return skip("Lambda function not readable; see aws.lambda")
	}
	id := fn.Env["JOBVM_AWS_SEAL_KEY_SECRET"]
	if id == "" {
		return skip("pull mode of the JIT config is off (no seal key secret named)")
	}
	info, err := c.api.Secret(ctx, id)
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return fail("check secretsmanager:DescribeSecret permission", "describe seal key secret: %v", err)
	}
	if !info.Exists || info.Deleted {
		return fail("apply the AWS Terraform module with the pull mode on",
			"seal key secret %s does not exist or is scheduled for deletion", id)
	}
	return pass("seal key secret %s exists (value not read)", id)
}

func (c *checker) images(ctx context.Context) provider.Result {
	params := []struct {
		arch, ssmName, wantEC2Arch string
	}{
		{"x64", fmt.Sprintf("/jobvm/%s/image/default/x64", c.name), "x86_64"},
		{"arm64", fmt.Sprintf("/jobvm/%s/image/default/arm64", c.name), "arm64"},
	}
	var problems []string
	for _, p := range params {
		info, err := c.api.ImageParameter(ctx, p.ssmName)
		if errors.Is(err, ErrNoClient) {
			return skip("%v", err)
		}
		if err != nil {
			return fail("check ssm:GetParameter and ec2:DescribeImages permissions",
				"read %s: %v", p.ssmName, err)
		}
		switch {
		case !info.ParamExists:
			problems = append(problems, p.ssmName+": parameter missing")
		case info.Value == "" || strings.EqualFold(info.Value, "UNSET"):
			problems = append(problems, p.ssmName+": AMI ID is UNSET")
		case !info.AMIExists:
			problems = append(problems, fmt.Sprintf("%s: AMI %s not found", p.ssmName, info.Value))
		case info.Arch != "" && info.Arch != p.wantEC2Arch && info.Arch != p.arch:
			problems = append(problems, fmt.Sprintf("%s: AMI %s is %s, want %s", p.ssmName, info.Value, info.Arch, p.wantEC2Arch))
		}
	}
	if len(problems) > 0 {
		r := fail("build or copy the runner AMI and write its ID to the SSM parameter", "%d runner image parameter(s) need attention", len(problems))
		r.Details = problems
		return r
	}
	return pass("x64 and arm64 SSM image parameters resolve to valid AMIs")
}

// forbiddenRunnerActions lists IAM actions a runner VM must never hold because
// they allow forging tags, spot warnings, image parameters or audit records.
var forbiddenRunnerActions = []string{
	"*",
	"*:*",
	"ec2:*",
	"ec2:createtags",
	"ec2:deletetags",
	"events:*",
	"events:putevents",
	"ssm:*",
	"ssm:putparameter",
	"cloudtrail:*",
}

// iamActionMatch reports whether an IAM action pattern (supporting '*' and
// '?') matches target.
func iamActionMatch(pattern, target string) bool {
	pi, ti := 0, 0
	star, match := -1, 0
	for ti < len(target) {
		switch {
		case pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == target[ti]):
			pi++
			ti++
		case pi < len(pattern) && pattern[pi] == '*':
			star = pi
			match = ti
			pi++
		case star >= 0:
			pi = star + 1
			match++
			ti = match
		default:
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func isForbiddenRunnerAction(norm string) bool {
	if slices.Contains(forbiddenRunnerActions, norm) {
		return true
	}
	for _, f := range forbiddenRunnerActions {
		if iamActionMatch(norm, f) {
			return true
		}
	}
	return false
}

func (c *checker) runnerRole(ctx context.Context) provider.Result {
	roleName := c.name + "-runner"
	role, err := c.api.Role(ctx, roleName)
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return warn("check iam:GetRole permissions", "read runner role %s: %v", roleName, err)
	}
	if !role.Exists {
		return pass("no runner role attached (default)")
	}
	var bad []string
	for _, act := range role.AllowedActions {
		norm := strings.ToLower(strings.TrimSpace(act))
		if isForbiddenRunnerAction(norm) {
			bad = append(bad, act)
		}
	}
	if len(bad) > 0 {
		r := fail("remove the forbidden action(s) from runner role "+roleName,
			"runner role %s allows %d forbidden action(s)", roleName, len(bad))
		r.Details = bad
		return r
	}
	return pass("runner role %s has no forbidden actions", roleName)
}

func (c *checker) imds(ctx context.Context) provider.Result {
	var problems []string
	for _, tname := range []string{c.name + "-x64", c.name + "-arm64"} {
		lt, err := c.api.LaunchTemplate(ctx, tname)
		if errors.Is(err, ErrNoClient) {
			return skip("%v", err)
		}
		if err != nil {
			return fail("check ec2:DescribeLaunchTemplateVersions permissions", "read launch template %s: %v", tname, err)
		}
		switch {
		case !lt.Exists:
			problems = append(problems, tname+": missing")
		case lt.IMDSTokens != "required":
			problems = append(problems, fmt.Sprintf("%s: http_tokens is %q, want required", tname, lt.IMDSTokens))
		case lt.IMDSHopLimit != 1:
			problems = append(problems, fmt.Sprintf("%s: http_put_response_hop_limit is %d, want 1", tname, lt.IMDSHopLimit))
		case lt.ShutdownBehavior != "" && lt.ShutdownBehavior != "terminate":
			problems = append(problems, fmt.Sprintf("%s: shutdown behavior is %q, want terminate", tname, lt.ShutdownBehavior))
		}
	}
	if len(problems) > 0 {
		r := fail("apply the AWS Terraform module", "%d launch template(s) fail IMDSv2 or shutdown checks", len(problems))
		r.Details = problems
		return r
	}
	return pass("x64 and arm64 launch templates require IMDSv2 (hop limit 1) and terminate on shutdown")
}

func (c *checker) vms(ctx context.Context) provider.Result {
	list, err := c.api.ListRunnerInstances(ctx, c.name)
	if errors.Is(err, ErrNoClient) {
		return skip("%v", err)
	}
	if err != nil {
		return fail("check ec2:DescribeInstances permissions", "list runner instances: %v", err)
	}
	maxAge := time.Duration(c.paramInt("max-hours", 6)) * time.Hour
	now := c.now()
	old, stopped := 0, 0
	for _, in := range list {
		if in.State == "stopped" || in.State == "stopping" {
			stopped++
		}
		if !in.LaunchedAt.IsZero() && now.Sub(in.LaunchedAt) > maxAge {
			old++
		}
	}
	if old > 0 || stopped > 0 {
		return warn("check the janitor schedule and controller logs",
			"%d runner instance(s): %d older than %s, %d stopped or stopping", len(list), old, maxAge, stopped)
	}
	return pass("%d runner instance(s), none orphaned", len(list))
}

// readTFState reads only non-sensitive outputs of a local Terraform state file.
func readTFState(dir string) (map[string]string, bool, error) {
	_, lerr := os.Stat(filepath.Join(dir, ".terraform.tfstate.lock.info"))
	locked := lerr == nil
	b, err := os.ReadFile(filepath.Join(dir, "terraform.tfstate"))
	if err != nil {
		return nil, locked, err
	}
	var st struct {
		Outputs map[string]struct {
			Value     any  `json:"value"`
			Sensitive bool `json:"sensitive"`
		} `json:"outputs"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, locked, err
	}
	out := map[string]string{}
	for k, v := range st.Outputs {
		if v.Sensitive {
			continue
		}
		switch x := v.Value.(type) {
		case string:
			out[k] = x
		case nil:
			out[k] = ""
		default:
			j, _ := json.Marshal(x)
			out[k] = string(j)
		}
	}
	return out, locked, nil
}
