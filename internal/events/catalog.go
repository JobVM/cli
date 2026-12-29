// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package events writes the decision events of the controller
// (docs/events.md). A decision event is one structured JSON log line with
// the field jobvm_event (the schema version). Each event also adds 1 to
// the counter jobvm_events_total{event,reason}.
//
// Rules:
//   - The event names and the reasons are a fixed list (this file). A test
//     checks that docs/events.md agrees with it.
//   - An event never holds a secret, a token, the log text of a job or the
//     value of an environment variable.
//   - Emit never blocks a job, never panics and returns no error.
package events

// OriginField is the log field with the origin value: a random value of
// the install (the env OriginEnv) that the runner VMs do not know. The
// readers of the events ask for it, because a VM can write a log entry
// with each other field (docs/events.md, "Origin of an event").
const (
	OriginField = "jobvm_origin"
	OriginEnv   = "JOBVM_EVENT_ORIGIN_TOKEN"
)

// SchemaVersion is the value of the field jobvm_event.
const SchemaVersion = 1

// Name is an event name.
type Name string

// Reason is the cause of an event. Each event has a fixed list of reasons.
type Reason string

// The event names.
const (
	WebhookReceived Name = "webhook.received"
	JobCheck        Name = "job.check"
	LaunchStart     Name = "launch.start"
	LaunchDone      Name = "launch.done"
	LaunchSkip      Name = "launch.skip"
	LaunchFail      Name = "launch.fail"
	LaunchFallback  Name = "launch.fallback"
	LaunchAdvice    Name = "launch.advice"
	LaunchOptimize  Name = "launch.optimize"
	LaunchCPUAuto   Name = "launch.cpu_auto"
	LaunchRAMAuto   Name = "launch.ram_auto"
	LaunchDisk      Name = "launch.disk"
	LaunchHedge     Name = "launch.hedge"
	// LaunchFailover: the region failover of a slow start
	// (launcher/failover.go).
	LaunchFailover Name = "launch.failover"
	// LaunchPrestart: a pre-start VM for a predicted later job of a run
	// (server/prestart.go).
	LaunchPrestart Name = "launch.prestart"
	RunnerStarted  Name = "runner.started"
	RunnerSwap     Name = "runner.swap"
	// RunnerRefused: a job that the public repository guard refuses took
	// a runner of this install (server/jobguard.go).
	RunnerRefused Name = "runner.refused"
	// GitHubBudget: the GitHub budget guard skipped an optional step
	// (server/ghbudget.go).
	GitHubBudget Name = "github.budget"
	VMPreempted  Name = "vm.preempted"
	// VMPreemptUnconfirmed: the agent of a spot VM wrote the preemption
	// notice, but GCE recorded no preemption in the hold of the cleanup
	// (server/preempt.go). No re-run.
	VMPreemptUnconfirmed Name = "vm.preempt_unconfirmed"
	// VMPreemptNotice: the cleanup read the spot notice from the guest
	// attribute jobvm/preempt, before the delete and before the provider
	// record (server/preempt.go; JOBVM_SPOT_EARLY_NOTICE). The guest
	// wrote it, so it is not proof of a preemption.
	VMPreemptNotice Name = "vm.preempt_notice"
	// RunRerun: the re-run task of a run attempt ended (server/rerun.go).
	// The reason is the final outcome of the re-run.
	RunRerun  Name = "run.rerun"
	VMDeleted Name = "vm.deleted"
	// VMBootFailure: the serial port of a VM that did not register had a
	// known boot failure signature (H3, internal/bootsig).
	VMBootFailure Name = "vm.boot_failure"
	RunnerRemoved Name = "runner.removed"
	// RunnerDeprecated: GitHub refused the runner version (H1,
	// a study).
	RunnerDeprecated Name = "runner.deprecated"
	JobRelaunch      Name = "job.relaunch"
	JobDead          Name = "job.dead"
	SpotFlip         Name = "spot.flip"
	UsageThreshold   Name = "usage.threshold"
	CacheOp          Name = "cache.op"
	// CachePrewarm: cache pre-warm on a push to the default branch
	// (server/prewarm.go, Terraform cache_prewarm, docs/cache.md).
	CachePrewarm  Name = "cache.prewarm"
	StickyOp      Name = "sticky.op"
	ConfigChange  Name = "config.change"
	LicenseState  Name = "license.state"
	TelemetrySend Name = "telemetry.send"
	JobTimeline   Name = "job.timeline"
	JobFailure    Name = "job.failure"
	CanaryRun     Name = "canary.run"
	QuotaHeadroom Name = "quota.headroom"
	JobUsage      Name = "job.usage"
	LaunchBrake   Name = "launch.brake"
	// SpendThreshold: a spend limit is near or reached, or the budget
	// stop started (server/spend.go).
	SpendThreshold Name = "spend.threshold"
	// ControlMode: an operator changed the mode of the install
	// (internal/control, server/control.go).
	ControlMode Name = "control.mode"
	// ConsoleLogin: a login with the console token, or a refused one.
	// ConsoleRerun: a person asked for a re-run in the console
	// (internal/console, Terraform console_actions).
	ConsoleLogin Name = "console.login"
	ConsoleRerun Name = "console.rerun"
	// ConsoleDenied: the console refused an action, or a call of its API with
	// a wrong token (internal/console/session.go).
	ConsoleDenied Name = "console.denied"
	// MarkerChange: a change marker is new, or it changed (internal/markers).
	MarkerChange    Name = "marker.change"
	ProvisionFailed Name = "job.provision_failed"
	// The optimizer (internal/optimize, docs/optimize.md).
	OptimizerFinding  Name = "optimizer.finding"
	OptimizerDecision Name = "optimizer.decision"
	OptimizerOutcome  Name = "optimizer.outcome"
	OptimizerToolCall Name = "optimizer.tool_call"
	OptimizerProposal Name = "optimizer.proposal"
	OptimizerPR       Name = "optimizer.pr"
	// JobSteps: the step names and times of a job from the completed
	// workflow_job webhook (server/runs.go).
	JobSteps Name = "job.steps"
	// RunState: the record of a workflow run from the workflow_run
	// webhook (server/runs.go).
	RunState Name = "run.state"
	// JobPreemptNotice: the agent of a spot VM got the preemption notice
	// (server/jobend.go, docs/spot-notice.md).
	JobPreemptNotice Name = "job.preempt_notice"
	// SpotHistory: the daily read of the spot preemption rate and price
	// history of Google (internal/spothistory, docs/capacity-advice.md).
	SpotHistory Name = "spot.history"
	// OSVScan: the opt-in daily lookup of the packages of recent jobs in
	// the OSV database (internal/osvscan, docs/telemetry.md "OSV lookup").
	OSVScan Name = "osv.scan"
	// JobAttestation: the runtime attestation of a job (opt-in,
	// server/attest.go, the design notes).
	JobAttestation Name = "job.attestation"
	// ProjectNAT: the hourly read of the NAT gateway metrics of the
	// install (internal/projectrecords, docs/project-records.md).
	ProjectNAT Name = "project.nat"
	// JobProjectRecords: the NAT and disk metrics of the VM of one job,
	// after the job (late data; internal/projectrecords).
	JobProjectRecords Name = "job.project_records"
	// ProjectIAM: the daily read of the role recommendations of the IAM
	// recommender for the runner service accounts (internal/projectrecords).
	ProjectIAM Name = "project.iam"
	// TestsLoad: the opt-in hourly load of the JUnit test results of the
	// profiles bucket to the BigQuery table test_results
	// (internal/testfacts, Terraform insights_tests).
	TestsLoad Name = "tests.load"
	// ImageWarm: one image warm-up disk of the default runner image in a
	// zone (internal/server/imagewarm.go, Terraform image_warmup).
	ImageWarm Name = "image.warm"
	// RunPaths: the changed paths of the commit range of a completed
	// workflow run, from one GitHub compare call (internal/runpaths, S7).
	RunPaths Name = "run.paths"
	// ScaleSetReconnect: the scale set listener forced a reconnect after
	// a stuck message poll (internal/scaleset/transport.go, G1).
	ScaleSetReconnect Name = "scaleset.reconnect"
	// ScaleSetLabelsMismatch: GitHub kept the old scale set labels after
	// an update and its retries (internal/scaleset/labels.go, G6).
	ScaleSetLabelsMismatch Name = "scaleset.labels_mismatch"
	// ScaleSetAssignedCapped: the listener capped TotalAssignedJobs at the
	// queued and running jobs of the REST API (internal/scaleset/assigned.go,
	// G2).
	ScaleSetAssignedCapped Name = "scaleset.assigned_capped"
	// JobDebugHold: the end of a pause on failure, with the minutes held
	// and the cost (label key debug=; server/debughold.go, docs/debug.md).
	JobDebugHold Name = "job.debug_hold"
	// VMBundleCheck: the bundle hash check of the agent did not pass for
	// a bundle (R-SR-2, docs/security.md "Bundle hash check").
	VMBundleCheck Name = "vm.bundle_check"
	// VMBootDegraded: a bundle download of the agent needed more than one
	// try or failed at boot, or the HTTP proxy refused it (guest
	// attribute jobvm/fetch-KIND; server/bootdegraded.go).
	VMBootDegraded Name = "vm.boot_degraded"
	// JobSecurity: the security notable events of the eBPF plugin of a
	// job (guest attribute jobvm/security; server/security.go,
	// docs/ebpf.md "Security notable events").
	JobSecurity Name = "job.security"
	// EgressAlert: a job connected to a domain that is not in the egress
	// baseline of its workflow, and the controller sent an alert to the
	// Pub/Sub topic (server/egressalert.go, docs/egress-baseline.md).
	EgressAlert Name = "egress.alert"
	// GitLabJob: a GitLab job that the webhook or the repair poll saw
	// (preview, server/gitlab.go, docs/gitlab.md). No launch yet.
	GitLabJob Name = "gitlab.job"
	// GitLabRunner: the runner janitor, the token rotation and the
	// one-time token fetch of the GitLab tag set runners (preview,
	// server/gitlab_maintain.go, server/gitlab_fetch.go, docs/gitlab.md).
	GitLabRunner Name = "gitlab.runner"
	// ConsolePasskey: a passkey of the console was created, deleted or
	// used, or the console refused one (internal/console/passkey.go).
	ConsolePasskey Name = "console.passkey"
)

// The reasons. One reason string can belong to more than one event.
const (
	Other Reason = "other" // a reason that is not in the list of the event

	// webhook.received (also queued, in_progress, completed below)
	Duplicate    Reason = "duplicate"
	Ignored      Reason = "ignored"
	BadSignature Reason = "bad_signature"
	// EnvMismatch, LabelMismatch: a queued job that this install ignores
	// (server/ignored.go; with a limit on the number).
	EnvMismatch   Reason = "env_mismatch"
	LabelMismatch Reason = "label_mismatch"
	Denied        Reason = "denied"
	BadRequest    Reason = "bad_request"
	Error         Reason = "error"

	// GitHub job states
	Queued     Reason = "queued"
	InProgress Reason = "in_progress"
	Completed  Reason = "completed"
	// run.state: the run was made (the workflow_run action "requested").
	Requested Reason = "requested"
	// job.steps: the job had more steps than the event keeps.
	Truncated Reason = "truncated"

	// job.check
	KnownGone         Reason = "known_gone"
	Unknown404        Reason = "unknown_404"
	Unknown404Wait    Reason = "unknown_404_wait"
	GitHubErrorOpen   Reason = "github_error_fail_open"
	GitHubErrorWait   Reason = "github_error_wait"
	FreshSkip         Reason = "fresh_skip"
	QuotaFullSkip     Reason = "quota_full_skip"
	CapFullSkip       Reason = "cap_full_skip"
	WebhookTrust      Reason = "webhook_trust"
	RuntimeVM         Reason = "vm"
	RuntimePool       Reason = "pool"
	RuntimeServerless Reason = "serverless"
	RuntimeWorker     Reason = "worker"
	JobGone           Reason = "job_gone"
	SpendLimit        Reason = "spend_limit"
	CapWait           Reason = "cap_wait"
	// launch.skip: the license cap is not full, but another controller
	// instance reads the shared serverless count; the job waits
	// (server/license.go).
	LicenseCountWait Reason = "license_count_wait"
	// launch.skip: the matrix of the job is at its strategy.max-parallel;
	// the job waits for a slot (server/maxparallel.go).
	MaxParallel Reason = "max_parallel"
	// launch.skip: the job ended during the insert, and the launch
	// deleted the new VM (server/jobended.go).
	JobEndedAfterInsert Reason = "job_ended_after_insert"
	// launch.skip: the delayed launch of a new runner attempt found that
	// another runner counts for the waiting job (server/swapdelay.go).
	CountedElsewhere Reason = "counted_elsewhere"
	// launch.skip: another task of the same job attempt has the runner name
	// (server/jitconflict.go).
	ParallelLaunch Reason = "parallel_launch"
	// launch.skip: the first VM of the job is in a zone that does not answer,
	// and the job can use no other zone (server/secondvm.go).
	ZoneSilent Reason = "zone_silent"
	SwapSpared Reason = "swap_spared"
	// OptionalSkipped: github.budget, an optional step did not run.
	OptionalSkipped Reason = "optional_skipped"
	SpareTaken      Reason = "spare_taken"
	// runner.swap: the runner that swap_spared counted as free did not
	// take the waiting job; the check made a runner (server/sparecheck.go).
	SpareGone Reason = "spare_gone"
	// runner.swap: the own runner of the started job is busy, and no
	// runner is counted for it yet. A check looks again after some
	// seconds (server/sparecheck.go, bug 37). spareTaken (server/swap.go)
	// also sends it for the waiting job of a taken counted runner.
	BusyWait    Reason = "busy_wait"
	Exists      Reason = "exists"
	NoCapacity  Reason = "no_capacity"
	NotOffered  Reason = "not_offered"
	Quota       Reason = "quota"
	OtherZone   Reason = "other_zone"
	OnDemand    Reason = "on_demand"
	OtherRegion Reason = "other_region"
	// launch.fallback: the provider refused the newest image of the
	// family; the VM has the last image that worked. launch.skip: there
	// is no such image, so the job waits some minutes for the access.
	OlderImage   Reason = "older_image"
	ImageWait    Reason = "image_wait"
	ZoneOrder    Reason = "zone_order"
	LowScoreSkip Reason = "low_score_skip"
	LowScoreKept Reason = "low_score_kept"
	// launch.advice: the quota view left out options that do not fit a
	// quota now; launch.skip: no option fits, the job waits
	// (internal/quotaview).
	QuotaSkip Reason = "quota_skip"
	QuotaWait Reason = "quota_wait"
	// launch.skip: a quota wait or a quota error of the insert moved the
	// launch to a delayed task (the task answered 2xx).
	QuotaWaitDelayed Reason = "quota_wait_delayed"
	// launch.advice: the provider refused an insert with a quota error
	// (the quota view was late); the launch tried the next option.
	QuotaInsert Reason = "quota_insert"
	// launch.optimize (auto mode): the goal, limit_unmet or no_data
	GoalCost         Reason = "cost"
	GoalSpeed        Reason = "speed"
	GoalAvailability Reason = "availability"
	GoalBalanced     Reason = "balanced"
	LimitUnmet       Reason = "limit_unmet"
	NoData           Reason = "no_data"
	// osv.scan: a package of recent jobs has known vulnerabilities.
	Vulnerable Reason = "vulnerable"
	// job.attestation: the envelope has a signature, has none (the
	// dry-run signer), or the job has no files to attest.
	Signed   Reason = "signed"
	Unsigned Reason = "unsigned"
	NoFiles  Reason = "no_files"
	// project.nat and job.project_records (docs/project-records.md).
	NATDrops  Reason = "nat_drops"
	DiskLimit Reason = "disk_limit"
	// project.iam: a recommendation of the IAM recommender.
	RemoveRole   Reason = "remove_role"
	ReplaceRole  Reason = "replace_role"
	NewRunner    Reason = "new_runner"
	NotQueued    Reason = "not_queued"
	AttemptLimit Reason = "attempt_limit"
	Rerun        Reason = "rerun"
	RetryOff     Reason = "retry_off"
	NoRepo       Reason = "no_repo"
	RerunError   Reason = "rerun_error"
	// NoRunCheck: the re-run without the run re-run (no state store)
	// cannot read the jobs of the run attempt, so it does not re-run.
	NoRunCheck Reason = "no_run_check"
	// vm.preempted (GitLab): the API token user is a person, not the user
	// of the first job, so the janitor does not retry (TM-8).
	RetryUser Reason = "retry_user"
	// run.rerun: the outcome of the re-run task (server/rerun.go; also
	// cancelled below).
	RerunJob     Reason = "job"     // one job: the job re-run
	RerunFailed  Reason = "run"     // two or more jobs: the re-run of all failed jobs of the run
	RerunRefused Reason = "refused" // GitHub refused the re-run (HTTP 4xx)
	RerunNone    Reason = "none"    // no job of the record failed: no re-run
	// vm.preempt_unconfirmed: no preemption record in the hold.
	NoRecord Reason = "no_record"
	// vm.preempt_notice: the guest attribute has the notice.
	GuestNotice  Reason = "guest_notice"
	JobDone      Reason = "job_done"
	JobCancelled Reason = "job_cancelled"
	PoweredOff   Reason = "powered_off"
	MaxAge       Reason = "max_age"
	MaxHours     Reason = "max_hours"
	NoRunner     Reason = "no_runner"
	RunnerIdle   Reason = "runner_idle"
	Idle         Reason = "idle"
	Busy422      Reason = "error_422_busy"
	// runner.removed and vm.deleted: the hung runner watchdog (server/lifecycle.go)
	Hung       Reason = "hung"
	RunnerHung Reason = "runner_hung"
	// runner.removed and vm.deleted: the runner or the VM that a launch
	// does not use (server/hedge.go releaseDelete, server/deleteevents.go;
	// details.step)
	LaunchRelease Reason = "launch_release"
	// vm.deleted and runner.deprecated (server/lifecycle.go)
	DeprecatedRunner Reason = "runner_deprecated"
	// vm.deleted and job.failure: a known boot failure signature
	// (server/bootfail.go)
	BootFailure Reason = "boot_failure"
	// vm.boot_failure: the classes of internal/bootsig
	BootKernel      Reason = "kernel"
	BootFileSystem  Reason = "file_system"
	BootEmergency   Reason = "emergency_mode"
	BootMemory      Reason = "memory"
	BootNetwork     Reason = "network"
	BootGuestAgent  Reason = "guest_agent"
	BootAgentLoader Reason = "agent_loader"
	// The agent refused the job before the runner start
	// (server/bootrefusal.go, bootsig.Refusals).
	BootAgentRefusal Reason = "agent_refusal"
	// job.provision_failed: the VMs of the job refused it at boot, and no
	// fail runner could show the reason in the job log.
	BootRefused Reason = "boot_refused"
	ExitCode    Reason = "exit_code"
	LogLine     Reason = "log_line"
	QueuedAgain Reason = "queued_again"
	Reconcile   Reason = "reconcile"
	// vm.deleted: a person or another tool deleted the VM, not the
	// controller (server/deletegone.go).
	External Reason = "external"
	// runner.removed: the offline registration of a VM that is gone
	// with no delete path of the controller (server/gonerunner.go).
	VMGone          Reason = "vm_gone"
	ScanLostWebhook Reason = "scan_lost_webhook"
	WorkerMove      Reason = "worker_move"
	// RunnerDeleted: the controller deleted the registration of a runner
	// while a job ran on it (TM-27), and the job failed (runnerdeleted.go).
	RunnerDeleted Reason = "runner_deleted"
	Expired       Reason = "expired"
	Permanent     Reason = "permanent"
	RelaunchLimit Reason = "relaunch_limit"
	Cancelled     Reason = "cancelled"
	EndedNoRunner Reason = "ended_no_runner"
	On            Reason = "on"
	// The operator modes (control.mode). Held: the mode or the budget
	// stop holds new work (server/control.go).
	ModeActive   Reason = "active"
	ModeDraining Reason = "draining"
	ModePaused   Reason = "paused"
	Held         Reason = "held"
	Off          Reason = "off"
	// The states of spend.threshold.
	SpendNear       Reason = "near"
	SpendReached    Reason = "reached"
	SpendBudgetStop Reason = "budget_stop"
	Percent80       Reason = "80"
	Percent100      Reason = "100"
	RestoreHit      Reason = "restore_hit"
	RestoreMiss     Reason = "restore_miss"
	Save            Reason = "save"
	SaveConflict    Reason = "save_conflict"
	Restored        Reason = "restored"
	Uploaded        Reason = "uploaded"
	TooLarge        Reason = "too_large"
	RestoreImage    Reason = "restore_image"
	RestoreSnapshot Reason = "restore_snapshot"
	RestoreEmpty    Reason = "restore_empty"
	RestoreFallback Reason = "restore_fallback"
	SaveStarted     Reason = "save_started"
	SaveThrottled   Reason = "save_throttled"
	SaveCap         Reason = "save_cap"
	SaveSkip        Reason = "save_skip"
	SaveError       Reason = "save_error"
	Warm            Reason = "warm"
	WarmError       Reason = "warm_error"
	PruneUnused     Reason = "prune_unused"
	PruneRepoSize   Reason = "prune_repo_size"
	PruneError      Reason = "prune_error"
	FirstStart      Reason = "first_start"
	Version         Reason = "version"
	Settings        Reason = "settings"

	// license.state (internal/license; also expired above)
	LicenseValid   Reason = "valid"
	LicenseNone    Reason = "none"
	Refreshed      Reason = "refreshed"
	RefreshError   Reason = "refresh_error"
	CloneSuspected Reason = "clone_suspected"

	// telemetry.send (internal/vendortel; also off and error above)
	Sent Reason = "sent"

	// vm.bundle_check (docs/security.md, "Bundle hash check")
	BundleMismatch Reason = "mismatch" // the SHA-256 differs: the agent refused the bundle
	BundleNoHash   Reason = "no_hash"  // no release hash: refused with enforce, used with warn

	// vm.boot_degraded (docs/events.md)
	GoogleAPIUnreachable Reason = "google_api_unreachable" // a bundle download from Cloud Storage needed more tries or failed
	ProxyRefused         Reason = "proxy_refused"          // the HTTP proxy refused CONNECT to Cloud Storage with a 403 or 407 (a configuration error)

	// job.security (docs/ebpf.md, "Security notable events"): the highest
	// severity of the events of the job.
	SecurityWarn Reason = "warn"
	SecurityInfo Reason = "info"

	// egress.alert (docs/egress-baseline.md)
	Published     Reason = "published"
	PublishFailed Reason = "publish_failed"

	// job.timeline (internal/jobend; also no_runner above)
	Complete Reason = "complete"
	Partial  Reason = "partial"
	// TimelineSkipped: a job with the conclusion skipped (for example
	// "if: false"). It never needs a runner, so it is not no_runner.
	TimelineSkipped Reason = "skipped"

	// job.failure: the failure classes of internal/jobend (also
	// max_hours and cancelled above)
	RunnerLost     Reason = "runner_lost"
	RunnerCrashed  Reason = "runner_crashed"
	Preempted      Reason = "preempted"
	VMNeverStarted Reason = "vm_never_started"
	OOMKill        Reason = "oom_kill"
	DiskFull       Reason = "disk_full"
	NetworkGitHub  Reason = "network_github"
	JobFault       Reason = "job"

	// canary.run (server/canary.go; also error above) and cache.prewarm
	// (server/prewarm.go)
	Dispatched      Reason = "dispatched"
	SkippedNoChange Reason = "skipped_no_change"
	Coalesced       Reason = "coalesced"
	RateLimited     Reason = "rate_limited"
	DispatchError   Reason = "dispatch_error"
	Started         Reason = "started"
	Success         Reason = "success"
	Failed          Reason = "failed"
	NotStarted      Reason = "not_started"
	Timeout         Reason = "timeout"

	// launch.cpu_auto (launcher/autocpu.go, docs/auto-mode.md)
	CPUAutoHistory   Reason = "history"
	CPUAutoNoHistory Reason = "no_history"
	CPUAutoCapped    Reason = "capped"
	CPUAutoMemory    Reason = "memory"

	// launch.ram_auto (launcher/autoram.go; also history, no_history and
	// capped above)
	RAMAutoOOM   Reason = "oom"
	RAMAutoLower Reason = "lower"
	RAMAutoNoFit Reason = "no_fit"
	// GoalSpeed ("speed") is also a reason of launch.cpu_auto: the speed rule.
	// launch.disk (launcher/disk.go, docs/cost.md "Disk")
	DiskLabel   Reason = "label"
	DiskAutoIO  Reason = "auto_io"
	DiskInstall Reason = "install_default"
	DiskSticky  Reason = "sticky"
	DiskWindows Reason = "windows"
	// launch.hedge (launcher/hedge.go)
	HedgeRunning  Reason = "running"
	HedgeNoOption Reason = "no_option"
	HedgeJITError Reason = "jit_error"
	HedgeWon      Reason = "hedge_won"
	PrimaryWon    Reason = "primary_won"
	BothFailed    Reason = "both_failed"
	HedgeJobEnded Reason = "job_ended"
	// launch.hedge of a regional insert (launcher/regionalhedge.go)
	RegionalFallback Reason = "regional_fallback"

	// launch.failover (the outcomes of launcher/failover.go)
	FailoverReplaced Reason = "replaced"
	FailoverSlowWon  Reason = "slow_won"
	FailoverOnline   Reason = "slow_online"
	FailoverFailed   Reason = "failover_failed"
	FailoverJITError Reason = "jit_error"
	FailoverCheckErr Reason = "check_error"

	// launch.prestart (server/prestart.go); also Brake, SpendLimit,
	// CapWait, Error
	PrestartStarted    Reason = "started"
	PrestartClaimed    Reason = "claimed"
	PrestartWaste      Reason = "waste"
	PrestartLate       Reason = "late"
	PrestartRunCap     Reason = "run_cap"
	PrestartInstallCap Reason = "install_cap"
	PrestartNotFit     Reason = "not_fit"

	// launch.skip: a pre-start VM of the run takes the job
	Prestart Reason = "prestart"

	// launch.skip: the launch brake is on (server/brake.go)
	Brake Reason = "brake"
	// job.provision_failed (server/provisionfail.go; also no_capacity,
	// quota and error above)
	Permission    Reason = "permission"
	UnknownReason Reason = "unknown"

	// job.usage (internal/jobend, docs/rightsizing.md)
	Sampled Reason = "sampled"
	Short   Reason = "short"

	// optimizer.* (internal/optimize; also error and denied above)
	FindingNew    Reason = "new"
	Gone          Reason = "gone"
	Fixed         Reason = "fixed"
	Reopened      Reason = "reopened"
	Accepted      Reason = "accepted"
	Dismissed     Reason = "dismissed"
	Verified      Reason = "verified"
	NoEffect      Reason = "no_effect"
	Regressed     Reason = "regressed"
	NotEnoughData Reason = "not_enough_data"
	CallOK        Reason = "ok"
	CallLimit     Reason = "limit"
	// Also console.denied.
	ActionsOff Reason = "actions_off"
	Conflict   Reason = "conflict"
	BadToken   Reason = "bad_token"
	Stored     Reason = "stored"
	// marker.change (internal/markers)
	MarkerAdded     Reason = "added"
	MarkerWaiting   Reason = "waiting"
	MarkerStarted   Reason = "started"
	MarkerRemoved   Reason = "removed"
	MarkerEnded     Reason = "wait_ended"
	MarkerPushedOut Reason = "pushed_out"
	MeasureOn       Reason = "measure_on"
	MeasureOff      Reason = "measure_off"
	Rejected        Reason = "rejected"
	Opened          Reason = "opened"

	// scaleset.reconnect: a message poll went over its deadline.
	PollStuck Reason = "poll_stuck"
	// scaleset.labels_mismatch: the update returned 200, and the read
	// back has other labels.
	UpdateIgnored Reason = "update_ignored"
	// scaleset.assigned_capped: the REST count of queued and running jobs
	// is lower than TotalAssignedJobs.
	QueuedJobs Reason = "queued_jobs"
	// gitlab.job: a GitLab job with a JobVM tag waits for a runner.
	QueuedSeen Reason = "queued_seen"
	// gitlab.runner: the plan of the runner janitor, a delete of the
	// janitor, a token rotation, a rotation that waits for a VM.
	PrunePlanned Reason = "prune_plan"
	Pruned       Reason = "pruned"
	Rotated      Reason = "rotated"
	Postponed    Reason = "postponed"
	// gitlab.runner: the one-time token fetch of a GitLab VM
	// (server/gitlab_fetch.go): the controller gave the token, or it
	// refused the fetch.
	TokenFetched Reason = "token_fetched"
	TokenRefused Reason = "token_refused"
	// job.debug_hold (also preempted above); vm.deleted: debug_hold
	DebugResumed  Reason = "resumed"
	DebugDeadline Reason = "deadline"
	DebugStopped  Reason = "stopped"
	DebugHoldEnd  Reason = "debug_hold"
	// console.passkey (also denied above)
	PasskeyCreated Reason = "created"
	PasskeyDeleted Reason = "deleted"
	PasskeyLogin   Reason = "login"
)

// Spec is one row of the event catalog.
type Spec struct {
	Name    Name
	Reasons []Reason
}

var runtimes = []Reason{RuntimeVM, RuntimePool, RuntimeServerless, RuntimeWorker}

// Catalog is the fixed list of events and their reasons, in the order of
// docs/events.md. The reason "other" is valid for each event.
var Catalog = []Spec{
	{WebhookReceived, []Reason{Queued, InProgress, Completed, Duplicate, Ignored, EnvMismatch, LabelMismatch, BadSignature, Denied, BadRequest, Error}},
	{JobCheck, []Reason{Queued, InProgress, Completed, KnownGone, Unknown404, Unknown404Wait, GitHubErrorOpen, GitHubErrorWait, FreshSkip, QuotaFullSkip, CapFullSkip, WebhookTrust}},
	{LaunchStart, runtimes},
	{LaunchDone, runtimes},
	{LaunchSkip, []Reason{JobGone, SpendLimit, Held, CapWait, LicenseCountWait, SwapSpared, Exists, Brake, Prestart, QuotaWait, QuotaWaitDelayed, MaxParallel, JobEndedAfterInsert, CountedElsewhere, ImageWait, ParallelLaunch, ZoneSilent}},
	{LaunchFail, []Reason{NoCapacity, NotOffered, Quota, Error}},
	{LaunchFallback, []Reason{OtherZone, OnDemand, OtherRegion, OlderImage}},
	{LaunchAdvice, []Reason{ZoneOrder, LowScoreSkip, LowScoreKept, QuotaSkip, QuotaInsert}},
	{LaunchOptimize, []Reason{GoalCost, GoalSpeed, GoalAvailability, GoalBalanced, LimitUnmet, NoData}},
	{LaunchCPUAuto, []Reason{CPUAutoHistory, CPUAutoNoHistory, CPUAutoCapped, GoalSpeed, CPUAutoMemory}},
	{LaunchRAMAuto, []Reason{CPUAutoHistory, CPUAutoNoHistory, CPUAutoCapped, RAMAutoOOM, RAMAutoLower, RAMAutoNoFit}},
	{LaunchDisk, []Reason{DiskLabel, DiskAutoIO, DiskInstall, DiskSticky, DiskWindows}},
	{LaunchHedge, []Reason{HedgeRunning, HedgeNoOption, HedgeJITError, HedgeWon, PrimaryWon, BothFailed, HedgeJobEnded, RegionalFallback, JobGone, Held}},
	{LaunchFailover, []Reason{FailoverReplaced, FailoverSlowWon, FailoverOnline, FailoverFailed, FailoverJITError, FailoverCheckErr, Held}},
	{LaunchPrestart, []Reason{PrestartStarted, PrestartClaimed, PrestartWaste, PrestartLate, PrestartRunCap, PrestartInstallCap, PrestartNotFit, Brake, SpendLimit, CapWait, Held, Error}},
	{RunnerStarted, runtimes},
	{RunnerRefused, []Reason{Denied}},
	{RunnerSwap, []Reason{NewRunner, SwapSpared, SpareTaken, SpareGone, BusyWait, NotQueued, Unknown404, AttemptLimit, Held, Error}},
	{GitHubBudget, []Reason{OptionalSkipped}},
	{VMPreempted, []Reason{Rerun, AttemptLimit, RetryOff, NoRepo, RerunError, RetryUser, Cancelled, NoRunCheck}},
	{VMPreemptUnconfirmed, []Reason{NoRecord}},
	{VMPreemptNotice, []Reason{GuestNotice}},
	{RunRerun, []Reason{RerunJob, RerunFailed, Cancelled, RerunRefused, RerunNone}},
	{VMDeleted, []Reason{JobDone, JobCancelled, PoweredOff, MaxAge, MaxHours, NoRunner, RunnerIdle, RunnerHung, DeprecatedRunner, DebugHoldEnd, BootFailure, LaunchRelease, Preempted, Reconcile, External}},
	{VMBootFailure, []Reason{BootKernel, BootFileSystem, BootEmergency, BootMemory, BootNetwork, BootGuestAgent, BootAgentLoader, BootAgentRefusal}},
	{RunnerRemoved, []Reason{PoweredOff, Idle, JobCancelled, Hung, LaunchRelease, BootFailure, Busy422, Error, VMGone}},
	{RunnerDeprecated, []Reason{ExitCode, LogLine}},
	{JobRelaunch, []Reason{QueuedAgain, Reconcile, ScanLostWebhook, WorkerMove, Preempted, AttemptLimit, RunnerDeleted}},
	{JobDead, []Reason{Expired, Permanent, RelaunchLimit, Cancelled, EndedNoRunner}},
	{SpotFlip, []Reason{On, Off}},
	{UsageThreshold, []Reason{Percent80, Percent100}},
	{CacheOp, []Reason{RestoreHit, RestoreMiss, Save, SaveConflict, Restored, Uploaded, TooLarge, Denied, Error}},
	{CachePrewarm, []Reason{Dispatched, SkippedNoChange, Coalesced, RateLimited, DispatchError}},
	{StickyOp, []Reason{RestoreImage, RestoreSnapshot, RestoreEmpty, RestoreFallback, SaveStarted, Save, SaveThrottled, SaveCap, SaveSkip, SaveError, Warm, WarmError, PruneUnused, PruneRepoSize, PruneError}},
	{ConfigChange, []Reason{FirstStart, Version, Settings}},
	{LicenseState, []Reason{LicenseValid, Expired, LicenseNone, Refreshed, RefreshError, CloneSuspected}},
	{TelemetrySend, []Reason{Sent, Off, Error}},
	{JobTimeline, []Reason{Complete, Partial, NoRunner, TimelineSkipped}},
	{JobFailure, []Reason{RunnerLost, RunnerCrashed, Preempted, VMNeverStarted, BootFailure, OOMKill, DiskFull, NetworkGitHub, MaxHours, JobFault, Cancelled}},
	{CanaryRun, []Reason{Dispatched, RateLimited, DispatchError, Started, Success, Failed, NotStarted, Timeout, Error}},
	{QuotaHeadroom, []Reason{Percent80, Percent100}},
	{JobUsage, []Reason{Sampled, Short}},
	{LaunchBrake, []Reason{On, Off}},
	{SpendThreshold, []Reason{SpendNear, SpendReached, SpendBudgetStop}},
	{ControlMode, []Reason{ModeActive, ModeDraining, ModePaused}},
	{ProvisionFailed, []Reason{NoCapacity, Quota, Permission, Error, UnknownReason, BootRefused}},
	{OptimizerFinding, []Reason{FindingNew, Gone, Fixed, Reopened}},
	{OptimizerDecision, []Reason{Accepted, Dismissed, Fixed, FindingNew}},
	{OptimizerOutcome, []Reason{Verified, NoEffect, Regressed, NotEnoughData}},
	{OptimizerToolCall, []Reason{CallOK, Denied, CallLimit, Error}},
	{OptimizerProposal, []Reason{Stored, Rejected}},
	{OptimizerPR, []Reason{Opened, Rejected, Denied, Error}},
	{JobSteps, []Reason{Complete, Truncated}},
	{RunState, []Reason{Requested, InProgress, Completed}},
	{JobPreemptNotice, []Reason{Complete, Partial}},
	{SpotHistory, []Reason{CallOK, NoData, Denied, Error}},
	{OSVScan, []Reason{CallOK, Vulnerable, Denied, Error}},
	{JobAttestation, []Reason{Signed, Unsigned, NoFiles, Exists, Denied, Error}},
	{ProjectNAT, []Reason{CallOK, NATDrops, Denied, Error}},
	{JobProjectRecords, []Reason{NATDrops, DiskLimit}},
	{ProjectIAM, []Reason{CallOK, RemoveRole, ReplaceRole, Denied, Error}},
	{TestsLoad, []Reason{CallOK, NoData, Denied, Error}},
	{ImageWarm, []Reason{Warm, Quota, NotOffered, Error}},
	{RunPaths, []Reason{CallOK, NoData, Denied, RateLimited, Error}},
	{ScaleSetReconnect, []Reason{PollStuck}},
	{ScaleSetLabelsMismatch, []Reason{UpdateIgnored}},
	{ScaleSetAssignedCapped, []Reason{QueuedJobs}},
	{JobDebugHold, []Reason{DebugResumed, DebugDeadline, Preempted, DebugStopped}},
	{VMBundleCheck, []Reason{BundleMismatch, BundleNoHash}},
	{VMBootDegraded, []Reason{GoogleAPIUnreachable, ProxyRefused}},
	{JobSecurity, []Reason{SecurityWarn, SecurityInfo}},
	{EgressAlert, []Reason{Published, PublishFailed}},
	{GitLabJob, []Reason{QueuedSeen, Ignored, Denied, RelaunchLimit, Completed, BadSignature, Error}},
	{GitLabRunner, []Reason{PrunePlanned, Pruned, Rotated, Postponed, TokenFetched, TokenRefused, Error}},
	{ConsoleLogin, []Reason{CallOK, Denied}},
	{ConsoleRerun, []Reason{RerunJob, RerunFailed, RerunRefused, CallLimit, Error}},
	{ConsoleDenied, []Reason{ActionsOff, Conflict, CallLimit, BadToken}},
	{ConsolePasskey, []Reason{PasskeyCreated, PasskeyDeleted, PasskeyLogin, Denied}},
	{MarkerChange, []Reason{MarkerAdded, MarkerWaiting, MarkerStarted, MeasureOn, MeasureOff, MarkerRemoved, MarkerEnded, MarkerPushedOut}},
}

var valid = func() map[Name]map[Reason]bool {
	m := map[Name]map[Reason]bool{}
	for _, s := range Catalog {
		rs := map[Reason]bool{Other: true}
		for _, r := range s.Reasons {
			rs[r] = true
		}
		m[s.Name] = rs
	}
	return m
}()

// Valid tells if the event exists and has this reason.
func Valid(n Name, r Reason) bool {
	return valid[n][r]
}

// StickyReason maps a sticky disk metric (op, outcome) of
// jobvm_sticky_disk_events_total to the reason of the event sticky.op.
func StickyReason(op, outcome string) Reason {
	switch op + "/" + outcome {
	case "restore/image":
		return RestoreImage
	case "restore/snapshot":
		return RestoreSnapshot
	case "restore/empty":
		return RestoreEmpty
	case "restore/fallback":
		return RestoreFallback
	case "save/started":
		return SaveStarted
	case "save/saved":
		return Save
	case "save/throttled":
		return SaveThrottled
	case "save/cap":
		return SaveCap
	case "save/skip_rule", "save/skip_fallback":
		return SaveSkip
	case "save/error":
		return SaveError
	case "warm/ok":
		return Warm
	case "warm/error":
		return WarmError
	case "prune/unused":
		return PruneUnused
	case "prune/repo_size":
		return PruneRepoSize
	case "prune/error":
		return PruneError
	}
	return Other
}
