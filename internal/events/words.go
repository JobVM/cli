// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import "strings"

// The readable words of the event names and of the reasons, for a person:
// the page Event log, and any other text that names an event. The JSON
// output, the log line and BigQuery keep the names of the catalog.

var nameWords = map[Name]string{
	WebhookReceived: "Webhook from GitHub", JobCheck: "Check of a job before its VM start",
	LaunchStart: "VM start: begin", LaunchDone: "VM started", LaunchSkip: "VM start not done", LaunchFail: "VM start failed",
	LaunchFallback: "VM start with another option", LaunchAdvice: "VM start: options left out or sorted", LaunchOptimize: "VM start: choice of the goal",
	LaunchCPUAuto: "VM start: automatic CPU count", LaunchRAMAuto: "VM start: automatic memory", LaunchDisk: "VM start: choice of the disk",
	LaunchHedge: "VM start: second VM for a slow start", LaunchFailover: "VM start: other region for a slow start", LaunchPrestart: "VM started before its job",
	RunnerStarted: "Runner started", RunnerSwap: "Runner took another job", RunnerRefused: "Runner took a refused job",
	GitHubBudget: "GitHub rate limit is low", VMPreempted: "Google stopped a spot VM", VMPreemptUnconfirmed: "Stop of a spot VM not confirmed",
	VMPreemptNotice: "Notice: Google stops a spot VM", RunRerun: "Automatic re-run of a workflow run", VMDeleted: "VM deleted",
	VMBootFailure: "VM did not boot", RunnerRemoved: "Runner removed from GitHub", RunnerDeprecated: "Runner version too old",
	JobRelaunch: "New VM start for a job", JobDead: "VM start given up", SpotFlip: "Spot VMs turned on or off", UsageThreshold: "Jobs of the license",
	CacheOp: "Cache", CachePrewarm: "Cache filled before the jobs", StickyOp: "Sticky disk", ConfigChange: "Settings or version changed",
	LicenseState: "License", TelemetrySend: "Telemetry sent", JobTimeline: "Job ended: its times", JobFailure: "Job failed: its cause",
	CanaryRun: "Canary run", QuotaHeadroom: "Quota nearly full", JobUsage: "Job ended: its CPU and memory", LaunchBrake: "Fewer VM starts after failures",
	SpendThreshold: "Spend limit", ControlMode: "Mode of the install changed", ConsoleLogin: "Login to the console", ConsoleRerun: "Re-run from the console",
	ConsoleDenied: "Console refused an action", ProvisionFailed: "Job got no runner", OptimizerFinding: "Finding", OptimizerDecision: "Decision for a finding",
	OptimizerOutcome: "Effect of a change", OptimizerToolCall: "Tool call of an agent", OptimizerProposal: "Proposal for a finding", OptimizerPR: "Draft pull request",
	JobSteps: "Job ended: its steps", RunState: "State of a workflow run", JobPreemptNotice: "Job got the stop notice of a spot VM",
	SpotHistory: "Read of the spot history", OSVScan: "Search for vulnerable packages", JobAttestation: "Attestation of a job",
	ProjectNAT: "Read of the NAT metrics", JobProjectRecords: "Job: network and disk limits", ProjectIAM: "Read of the role advice of Google",
	TestsLoad: "Load of the test results", ImageWarm: "Image made warm", RunPaths: "Read of the changed files", ScaleSetReconnect: "Scale set connected again",
	ScaleSetLabelsMismatch: "Scale set has old labels", ScaleSetAssignedCapped: "Scale set: job count corrected", JobDebugHold: "Pause of a failed job ended",
	VMBundleCheck: "Check of a bundle on a VM", VMBootDegraded: "Slow download at the VM start", JobSecurity: "Security events of a job",
	EgressAlert: "Job connected to a new domain", GitLabJob: "GitLab job", GitLabRunner: "GitLab runner", ConsolePasskey: "Passkey",
	MarkerChange: "Change marker",
}

// reasonWords are the reasons that need other words than their name.
var reasonWords = map[Reason]string{
	Other: "another reason", EnvMismatch: "for another install", LabelMismatch: "labels of another runner", Ignored: "not for this install",
	Denied: "refused", BadSignature: "wrong signature", BadRequest: "not readable", InProgress: "running", Queued: "waiting", Completed: "ended", Requested: "created",
	Truncated: "too many steps for the event", KnownGone: "the job ended before", Unknown404: "GitHub does not know the job", Unknown404Wait: "GitHub does not know the job yet",
	GitHubErrorOpen: "GitHub error: the VM start continues", GitHubErrorWait: "GitHub error: JobVM waits", FreshSkip: "no check: the job is new",
	QuotaFullSkip: "no check: a quota is full", CapFullSkip: "no check: the limit is reached", WebhookTrust: "no check: the webhook is new",
	RuntimeVM: "on a VM", RuntimePool: "from a warm pool", RuntimeServerless: "serverless", RuntimeWorker: "on a worker", JobGone: "the job ended",
	SpendLimit: "a spend limit is reached", CapWait: "the limit of the install is reached", LicenseCountWait: "count for the license runs",
	MaxParallel: "max-parallel of the workflow is reached", JobEndedAfterInsert: "the job ended during the VM start", CountedElsewhere: "another runner is free", ParallelLaunch: "another try starts the VM", ZoneSilent: "the zone does not answer",
	SwapSpared: "another runner is free", OptionalSkipped: "an optional step did not run", SpareTaken: "the free runner has a job", SpareGone: "the free runner is gone",
	BusyWait: "the runner is busy", Exists: "exists already", NoCapacity: "Google has no free VM", NotOffered: "the zone does not have this machine", Quota: "a quota is full",
	OtherZone: "in another zone", OnDemand: "standard VM, not spot", OtherRegion: "in another region", OlderImage: "with an older image", ImageWait: "waits for the image",
	ZoneOrder: "zones sorted", LowScoreSkip: "little capacity: left out", LowScoreKept: "little capacity: used", QuotaSkip: "a quota is full: left out",
	QuotaWait: "waits for a quota", QuotaWaitDelayed: "waits for a quota", QuotaInsert: "a quota refused the VM", GoalCost: "lowest cost", GoalSpeed: "highest speed",
	GoalAvailability: "best availability", GoalBalanced: "balance of cost and speed", LimitUnmet: "no option meets the limit", CallOK: "done",
	NATDrops: "NAT dropped connections", DiskLimit: "the disk was at its limit", RemoveRole: "a role is not used", ReplaceRole: "a smaller role is enough",
	NotQueued: "the job does not wait", AttemptLimit: "too many tries", Rerun: "re-run started", RetryOff: "automatic re-run is off", NoRepo: "repository not known",
	RerunError: "the re-run failed", NoRunCheck: "no re-run: the jobs are not readable", RetryUser: "no retry: the token is of a person", RerunJob: "one job",
	RerunFailed: "all failed jobs", RerunNone: "none", NoRecord: "Google has no record", GuestNotice: "notice on the VM", JobDone: "the job ended",
	PoweredOff: "the VM is off", MaxAge: "older than its limit", MaxHours: "ran longer than its limit", NoRunner: "no runner", RunnerIdle: "no job for the runner",
	Idle: "no job", Busy422: "still busy", Hung: "stopped to answer", RunnerHung: "the runner stopped to answer", LaunchRelease: "the VM start did not need it",
	DeprecatedRunner: "runner version too old", BootFailure: "did not boot", BootAgentLoader: "loader of the agent", BootAgentRefusal: "the agent refused the job",
	BootRefused: "the VM refused the job", ExitCode: "seen in the exit code", LogLine: "seen in the log", QueuedAgain: "waits again", Reconcile: "found in the regular check",
	External: "not by JobVM", VMGone: "the VM is gone", ScanLostWebhook: "a webhook did not arrive", WorkerMove: "moved to another worker", Permanent: "cannot work",
	RelaunchLimit: "too many VM starts", EndedNoRunner: "ended with no runner", Held: "the install is paused", SpendBudgetStop: "budget stop", Percent80: "80 % used",
	Percent100: "100 % used", RestoreHit: "found", RestoreMiss: "not found", Save: "saved", SaveConflict: "saved by another job", RestoreFallback: "restored from another key",
	RestoreEmpty: "nothing to restore", SaveThrottled: "not saved: too soon", SaveCap: "not saved: too many saves", SaveSkip: "not saved: a rule",
	PruneUnused: "deleted: not used", PruneRepoSize: "deleted: too much space", PruneError: "delete failed", WarmError: "not made warm", CloneSuspected: "used by two installs",
	RefreshError: "not renewed", Refreshed: "renewed", BundleMismatch: "wrong checksum", BundleNoHash: "no checksum", GoogleAPIUnreachable: "Google did not answer",
	ProxyRefused: "the proxy refused it", SecurityWarn: "warning", SecurityInfo: "information", PublishFailed: "alert not sent", Published: "alert sent",
	RunnerLost: "the runner was lost", RunnerCrashed: "the runner program stopped", Preempted: "Google stopped the VM", VMNeverStarted: "the VM did not start", OOMKill: "no memory left", DiskFull: "no disk space left",
	NetworkGitHub: "GitHub not reachable", SkippedNoChange: "nothing changed", Coalesced: "joined with another run", RateLimited: "rate limit",
	Dispatched: "workflow started", DispatchError: "workflow not started", CPUAutoHistory: "from earlier runs", CPUAutoNoHistory: "no earlier run",
	CPUAutoCapped: "at the limit", CPUAutoMemory: "for the memory", RAMAutoOOM: "more: an earlier run had no memory left", RAMAutoLower: "less memory",
	RAMAutoNoFit: "no machine fits", DiskLabel: "from the label", DiskAutoIO: "for many disk operations", DiskInstall: "default of the install",
	DiskSticky: "for a sticky disk", DiskWindows: "for Windows", HedgeNoOption: "no other option", HedgeJITError: "GitHub gave no runner", HedgeWon: "the second VM was first",
	PrimaryWon: "the first VM was first", BothFailed: "both VMs failed", HedgeJobEnded: "the job ended", RegionalFallback: "one zone in place of the region",
	FailoverReplaced: "the new VM took the job", FailoverSlowWon: "the slow VM was first", FailoverOnline: "the slow VM started", FailoverFailed: "the new VM failed",
	FailoverCheckErr: "the check failed", PrestartClaimed: "a job took it", PrestartWaste: "no job took it", PrestartLate: "too late", PrestartRunCap: "limit of the run",
	PrestartInstallCap: "limit of the install", PrestartNotFit: "does not fit the job", Prestart: "a VM is ready already", Brake: "JobVM slowed down new VMs",
	UnknownReason: "not known", Sampled: "measured", Short: "too short to measure", FindingNew: "new", CallLimit: "too many calls", ActionsOff: "actions are off",
	Conflict: "changed by another person", PollStuck: "no answer", UpdateIgnored: "GitHub kept the old labels", QueuedJobs: "fewer jobs wait",
	QueuedSeen: "waiting", PrunePlanned: "delete planned", Pruned: "deleted", Rotated: "new token", TokenFetched: "token given", TokenRefused: "token refused",
	DebugDeadline: "end of its time", DebugHoldEnd: "end of the pause", TimelineSkipped: "skipped by the workflow", Complete: "all data", Partial: "a part of the data",
}

// pairWords are the reasons with another meaning in one event.
var pairWords = map[Name]map[Reason]string{
	JobFailure:       {JobFault: "the job itself failed", BootFailure: "the VM did not boot"},
	LicenseState:     {LicenseNone: "no license"},
	CanaryRun:        {Started: "running", Success: "passed"},
	LaunchCPUAuto:    {CPUAutoMemory: "for the memory"},
	VMBootFailure:    {BootMemory: "no memory left"},
	SpotHistory:      {NoData: "no data"},
	MarkerChange:     {MarkerAdded: "added", MarkerWaiting: "added, waits for the change", MarkerStarted: "the change is active", MeasureOn: "measured from here", MeasureOff: "ignored", MarkerRemoved: "removed", MarkerEnded: "ended: no change in 30 days", MarkerPushedOut: "removed: the list was full"},
	JobPreemptNotice: {Complete: "in time", Partial: "a part of the data"},
}

// Words is the event in readable words. An event that is not in the catalog
// keeps its name.
func (n Name) Words() string {
	if w := nameWords[n]; w != "" {
		return w
	}
	return string(n)
}

// ReasonWords is the reason of an event in readable words.
func ReasonWords(n Name, r Reason) string {
	if w := pairWords[n][r]; w != "" {
		return w
	}
	if w := reasonWords[r]; w != "" {
		return w
	}
	return strings.ReplaceAll(string(r), "_", " ")
}
