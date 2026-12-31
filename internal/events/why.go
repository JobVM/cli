// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/quotaname"
	"github.com/jobvm/cli/internal/scrub"
	"github.com/jobvm/cli/internal/textcut"
)

// Why tells why a job waits or got no runner, and what the user does
// next. "jobvm logs", the doctor stage first-job and the console Job page
// show it.
type Why struct {
	Code   string `json:"code"` // a fixed word, for example env_mismatch
	Reason string `json:"reason"`
	Next   string `json:"next"`
	// Unchecked: the reason comes from a line with no origin value
	// (docs/events.md, "Origin of an event"). Each VM of the project can
	// write such a line.
	Unchecked bool `json:"unchecked,omitempty"`
	// CanRun: the job has a VM and can run now. JobVM learns the start of
	// a GitLab job only at its end.
	CanRun bool `json:"-"`
}

// uncheckedNote is the note of an Unchecked reason.
const uncheckedNote = "not checked: a VM of the project can write this log line"

// Line is the line "reason: ..." of the CLI.
func (w Why) Line() string {
	if w.Unchecked {
		return "reason (" + uncheckedNote + "): " + w.Reason
	}
	return "reason: " + w.Reason
}

// LineRecord makes a Record of a controller log line that is not an event.
// Explain reads the message (Reason) and the detail "cause".
func LineRecord(msg, cause string) Record {
	return Record{Reason: msg, Details: map[string]any{"cause": cause}, Unchecked: true}
}

// sameLaunch is the longest time from the event of a launch to the line
// of the task handler about the end of the same launch.
const sameLaunch = 30 * time.Second

// Explain reads the records of one job, newest first, and returns the
// state of the job at the newest decision. ok is false when no record
// tells a reason, or when the job started: a job that started never waits
// again (a re-run has a new job ID), but a late launch can still write a
// record.
//
// Some records count only when no better one exists:
//   - a line of the task handler ("task: ..."): the event of the same
//     launch comes before it and has the exact cause;
//   - a line of a scale set: it has the run, so it can be about another
//     job of the run;
//   - a second "queued" webhook: it starts no launch, and it can come
//     after the result of the launch;
//   - an event of an install that ignored the job.
func Explain(rs []Record) (Why, bool) {
	for i := range rs {
		if rs[i].Event == string(RunnerRefused) {
			return explainOne(&rs[i], rs)
		}
	}
	if slices.ContainsFunc(rs, started) {
		return Why{}, false
	}
	var task, set, second, ignored *Record
	keep := func(p **Record, r *Record) {
		if *p == nil {
			*p = r
		}
	}
	for i := range rs {
		r := &rs[i]
		line := r.Event == ""
		switch {
		case r.Event == string(WebhookReceived) && (r.Reason == string(EnvMismatch) || r.Reason == string(LabelMismatch)):
			keep(&ignored, r)
			continue
		case r.Event == string(WebhookReceived) && r.Reason == string(Duplicate):
			keep(&second, r)
			continue
		case line && strings.HasPrefix(r.Reason, "scaleset: "):
			keep(&set, r)
			continue
		case line && strings.HasPrefix(r.Reason, "task: "):
			if _, ok := explainOne(r, rs); ok {
				keep(&task, r)
			}
			continue
		}
		w, ok := explainOne(r, rs)
		if !ok {
			continue
		}
		if task != nil && (!result(r) || task.Time.Sub(r.Time) > sameLaunch) {
			break // the line is newer than this state
		}
		return w, w.Code != ""
	}
	for _, r := range []*Record{task, set, second} {
		if r != nil {
			if w, ok := explainOne(r, rs); ok {
				return w, true
			}
		}
	}
	if ignored == nil {
		return Why{}, false
	}
	w := WhyEnv(ignored.word("job_env"), ignored.word("install_env"))
	if ignored.Reason == string(LabelMismatch) {
		w = WhyLabel(ignored.text("label"))
	}
	w.Unchecked = ignored.Unchecked
	return w, true
}

// otherRunner tells if a runner that is not a fail runner took the job, for
// example a runner of another install that serves the same repository.
func otherRunner(rs []Record) bool {
	return slices.ContainsFunc(rs, func(r Record) bool {
		return (r.Event == string(RunnerStarted) || r.Event == string(JobTimeline)) && r.Runner != "" && !strings.HasSuffix(r.Runner, "-f")
	})
}

// ExplainStopped tells why JobVM itself stopped a job that has a runner
// and a timeline: the fail runner of a permanent launch error took it
// (for example a wrong label), or a runner refused it. Such a job never
// ran a step, so it has no error signature. rs are the records of the
// job, newest first. ok is false for each other job.
func ExplainStopped(rs []Record) (Why, bool) {
	for i := range rs {
		r := &rs[i]
		if r.Event == string(RunnerRefused) ||
			r.Event == string(JobDead) && r.Reason == string(Permanent) && r.text("fail_runner") == "true" && !otherRunner(rs) {
			return explainOne(r, rs)
		}
	}
	return Why{}, false
}

// ExplainEnded tells why a job that started failed, when JobVM knows it:
// JobVM stopped the job itself (ExplainStopped), or the kernel stopped a
// process because the VM or a container had no free memory. rs are the
// records of the job, newest first. ok is false for each other job, also
// for a job that passed, and for a kill that is not the cause (KillFact).
func ExplainEnded(rs []Record) (Why, bool) {
	if i := slices.IndexFunc(rs, func(r Record) bool { return r.Event == string(JobTimeline) }); i >= 0 && rs[i].text("conclusion") == "success" {
		return Why{}, false // for example, another install ran the job
	}
	if w, ok := ExplainStopped(rs); ok {
		return w, ok
	}
	i := slices.IndexFunc(rs, func(r Record) bool { return r.Event == string(JobFailure) })
	// A kill at a memory limit of the job has the class job.
	if i < 0 || !killIsCause(&rs[i], rs) {
		return Why{}, false
	}
	return explainOOM(&rs[i], rs), true
}

// killIsCause tells if the memory kill of the job.failure event r can be
// the cause of the failed job. It is not the cause of a job that a person
// canceled, or that was at its time limit. A kill at a memory limit counts
// only for a process of the job, and only when no other cause has a class.
// It is not the cause too when its step passed, or when only another step
// failed.
func killIsCause(r *Record, rs []Record) bool {
	limit := r.text("oom_cause") == string(OOMLimit)
	if r.Reason != string(OOMKill) && (!limit || r.Reason != string(JobFault)) || limit && r.text("oom_victim_outside") == "true" {
		return false
	}
	switch Conclusion(rs) {
	case "cancelled", "canceled", "timed_out", "startup_failure":
		return false
	}
	victim := r.text("oom_victim_step")
	if victim == "" {
		return true // the step of the kill is not known
	}
	failed := 0
	for _, s := range stepExits(rs) {
		if s.Exit == nil {
			continue
		}
		if s.Step == victim || s.Name == victim {
			return *s.Exit != 0
		}
		if *s.Exit != 0 {
			failed++
		}
	}
	return failed != 1
}

type stepExit struct {
	Step string `json:"step"`
	Name string `json:"name"`
	Exit *int64 `json:"exit"`
}

// stepExits are the exit codes of the steps (details.health of the newest
// job.timeline event).
func stepExits(rs []Record) []stepExit {
	i := slices.IndexFunc(rs, func(r Record) bool { return r.Event == string(JobTimeline) })
	if i < 0 {
		return nil
	}
	var d struct {
		Health struct {
			Steps []stepExit `json:"steps"`
		} `json:"health"`
		Names []stepExit `json:"step_name_list"`
	}
	b, err := json.Marshal(map[string]any{"health": rs[i].Details["health"], "step_name_list": rs[i].Details["step_name_list"]})
	if err != nil || json.Unmarshal(b, &d) != nil {
		return nil
	}
	for i := range d.Health.Steps {
		s := &d.Health.Steps[i]
		for _, n := range d.Names {
			if n.Step == s.Step && s.Name == "" {
				s.Name = n.Name
			}
		}
	}
	return d.Health.Steps
}

// Conclusion is the conclusion of the job from its newest job.failure
// event, or else from its newest job.timeline event. "": not known.
func Conclusion(rs []Record) string {
	for _, n := range []Name{JobFailure, JobTimeline} {
		if i := slices.IndexFunc(rs, func(r Record) bool { return r.Event == string(n) }); i >= 0 {
			if s := rs[i].text("conclusion"); s != "" {
				return s
			}
		}
	}
	return ""
}

// KillFact is one sentence about the memory kill of the newest job.failure
// event, for a job with another cause (ExplainEnded is false). "": no kill.
func KillFact(rs []Record) string {
	i := slices.IndexFunc(rs, func(r Record) bool { return r.Event == string(JobFailure) })
	if i < 0 || rs[i].number("oom_kills") <= 0 {
		return ""
	}
	r := &rs[i]
	s := "An additional fact: " + killedText(r)
	switch OOMCause(r.text("oom_cause")) {
	case OOMLimit:
		s += " at a memory limit"
	case OOMVMFull:
		s += ", because the VM had no free memory"
	default:
		s += ", because the VM or a container had no free memory"
	}
	if r.text("oom_victim_outside") == "true" && r.number("oom_kills") == 1 {
		s += ". It is not a process of the job"
	}
	return s
}

// killedText tells which process the kernel stopped.
func killedText(r *Record) string {
	n := r.number("oom_kills")
	killed := "the kernel stopped 1 process"
	if n > 1 {
		killed = fmt.Sprintf("the kernel stopped %d processes", n)
	}
	if v := r.text("oom_victim"); v != "" {
		if s := r.text("oom_victim_step"); s != "" {
			v += " in the step " + s
		}
		if n > 1 {
			v = "the first: " + v
		}
		killed += " (" + v + ")"
	}
	return killed
}

// explainOOM is the Why of a job.failure event with an OOM kill. The
// controller writes the cause (oom_cause). For an older event, only the
// memory samples are there, so the text gives a limit only as probable.
// The memory values are in the job.usage event of the job. The kill can
// also come from a memory limit: of a container of the job, or of a
// service of JobVM (then oom_victim_outside is true). More memory for the
// VM does not help then.
func explainOOM(r *Record, all []Record) Why {
	w := Why{Code: string(OOMKill), Unchecked: r.Unchecked}
	n, killed := r.number("oom_kills"), killedText(r)
	var peak, total int64
	for i := range all {
		u := &all[i]
		if u.Event != string(JobUsage) || u.number("mem_max_mb") <= 0 || u.number("mem_total_mb") <= 0 {
			continue
		}
		peak, total = u.number("mem_max_mb"), u.number("mem_total_mb")
		w.Unchecked = w.Unchecked || u.Unchecked
		break
	}
	cause := OOMCause(r.text("oom_cause"))
	switch cause {
	case OOMVMFull, OOMLimit, OOMLikelyLimit, OOMUnknown:
	default:
		cause = OOM{UsedMB: peak, TotalMB: total}.Cause()
	}
	samples, larger := "", "use a larger ram= in the label"
	if total > 0 {
		samples = fmt.Sprintf(". The highest memory use in the samples (one each 5 s) was %d MB of %d MB", peak, total)
		larger += fmt.Sprintf(", for example ram=%d", nextRAM(total))
	}
	outside := r.text("oom_victim_outside") == "true" && n <= 1
	switch {
	case cause == OOMVMFull:
		w.Reason = "the job ran out of memory: " + killed
		switch {
		case total > 0 && float64(peak)*100 >= float64(total)*VMFullPercent:
			w.Reason += fmt.Sprintf(". The highest memory use was %d MB, and the VM has %d MB", peak, total)
		case total > 0: // the memory filled between two samples
			w.Reason += fmt.Sprintf(". The VM has %d MB", total)
		}
		w.Next = larger + ". Then run the job again"
	case cause == OOMLimit:
		w.Reason = "a memory limit inside the job, for example of a container, was reached: " + killed + ". The VM did not run out of memory"
		w.Next = "use a higher memory limit for the container or the service. A larger ram= in the label does not help"
	case cause == OOMLikelyLimit && outside:
		w.Reason = killed + ". It is not a process of the job. Probably it reached its own memory limit, but the VM memory can also fill between two samples" + samples
		w.Next = "look for the cause in the log of the failed step. If the job needs much memory, " + larger
	case cause == OOMLikelyLimit:
		w.Reason = killed + ". Probably a memory limit was reached, for example of a container, but the VM memory can also fill between two samples" + samples
		w.Next = "if a container has a memory limit, use a higher limit. Else " + larger
	default:
		w.Reason = killed + " because the VM or a container had no free memory" + samples
		w.Next = "if a container has a memory limit, use a higher limit. Else " + larger
	}
	return w
}

// nextRAM is the ram= value (GB) of the next larger memory size: two times
// the power of two that is not smaller than the memory of the VM. The job
// summary of the agent uses the same rule (startup.sh).
func nextRAM(totalMB int64) int64 {
	n := int64(2)
	for n*1024 < totalMB && n < 1<<12 {
		n *= 2
	}
	return n * 2
}

// number is a detail that is a count, or 0.
func (r *Record) number(k string) int64 {
	switch v := r.Details[k].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

// Number is the detail k of the event as a whole number, or 0.
func (r *Record) Number(k string) int64 { return r.number(k) }

// started tells if r shows that the job started or ended.
func started(r Record) bool {
	switch Name(r.Event) {
	case RunnerStarted, JobTimeline, JobSteps, JobUsage, JobFailure:
		return true
	case WebhookReceived:
		// Also a webhook that the controller refused or could not queue.
		a, _ := r.Details["action"].(string)
		return r.Reason == string(InProgress) || r.Reason == string(Completed) || a == string(InProgress) || a == string(Completed)
	}
	return false
}

// result tells if r is the result of a launch, not only its start.
func result(r *Record) bool {
	switch Name(r.Event) {
	case WebhookReceived, LaunchStart, LaunchDone:
		return false
	}
	return true
}

// WhyEnv is the Why of a job for another env.
func WhyEnv(job, install string) Why {
	job, install = cmp.Or(cleanText(job), "production"), cmp.Or(cleanText(install), "production")
	asks := fmt.Sprintf("the label asks for env=%s", job)
	if job == "production" {
		asks = "the label has no valid env=, so the job is for the env production"
	}
	next := fmt.Sprintf("to use this install, put env=%s in the label, for example runs-on: jobvm/cpu=2/env=%s", install, install)
	if install == "production" {
		next = fmt.Sprintf("to use this install, remove env=%s from the label", job)
	}
	return Why{Code: string(EnvMismatch), Reason: fmt.Sprintf("%s, and this install has the env %s: it ignores the job", asks, install),
		Next: next + ". If another install has the env " + job + ", use the --name of that install"}
}

// WhyLabel is the Why of a job with no JobVM label. label is the label
// that is almost a JobVM label, or all labels of the job.
func WhyLabel(label string) Why {
	return Why{Code: string(LabelMismatch), Reason: fmt.Sprintf("the label %q is not a JobVM label: JobVM ignores the job", cleanText(label)),
		Next: "use a label that is jobvm or starts with jobvm/, for example runs-on: jobvm/cpu=2"}
}

// cleanText makes a value of a record safe for a terminal: one line, no
// control character, no secret, a limited length.
func cleanText(s string) string {
	// The scrub is first: Printable removes the ESC of a color, and the scrub
	// needs it.
	return textcut.Bytes(textcut.Printable(scrub.Text(textcut.Bytes(s, 2000))), 300)
}

func (r *Record) text(k string) string {
	switch v := r.Details[k].(type) {
	case nil:
		return ""
	case string:
		return cleanText(v)
	default:
		return cleanText(fmt.Sprint(v))
	}
}

// step is the text of a detail for the next step. A VM of the project can
// write an Unchecked record, so its text gives no step: the user or an
// agent could run a command of a job.
func (r *Record) step(k string) string {
	if r.Unchecked {
		return ""
	}
	return r.text(k)
}

// word is a detail that is one short word, for example an env or a cap. An
// Unchecked record with another text gives "unknown".
func (r *Record) word(k string) string {
	v := r.text(k)
	if r.Unchecked && v != "" && !shortWord.MatchString(v) {
		return "unknown"
	}
	return v
}

var shortWord = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// done is the answer "the job started, or it needs no reason".
var done = Why{}

const (
	nextWait   = "wait: the job starts by itself"
	nextErrors = "run jobvm doctor --stage deployed and do the fix of each FAIL"
)

// explainOne explains one record. ok is false for a record that tells
// nothing about the reason.
func explainOne(r *Record, all []Record) (Why, bool) {
	w, ok := explainRecord(r, all)
	w.Unchecked = ok && w.Code != "" && r.Unchecked
	return w, ok
}

func explainRecord(r *Record, all []Record) (Why, bool) {
	code := r.Reason
	why := func(reason, next string) (Why, bool) { return Why{Code: code, Reason: reason, Next: next}, true }
	switch Name(r.Event) {
	case "":
		return explainLine(r)
	case WebhookReceived:
		switch Reason(r.Reason) {
		case Denied:
			return explainDenied(r)
		case Error:
			return why("JobVM could not accept the job", "wait 10 minutes: JobVM asks GitHub for the job again. If the job still waits, "+nextErrors)
		case Ignored:
			if a := r.text("action"); a != "" && a != "queued" {
				return why("GitHub holds the job (state "+a+"), and it sent no \"queued\" webhook yet",
					"open the run on GitHub: it can wait for an approval of an environment")
			}
			return done, true // the job started or ended before this webhook
		case Queued, Duplicate:
			return why("JobVM is starting a VM for the job", "wait 1 minute, then look again. After 5 minutes, "+nextErrors)
		}
	case LaunchStart:
		return why("JobVM is creating a VM for the job", "wait 1 minute, then look again")
	case LaunchDone:
		if r.text("forge") == "gitlab" {
			return gitlabCanRun(r)
		}
		vm := cmp.Or(cleanText(r.VM), "of the job")
		return why("The VM "+vm+" is ready, but this job did not start yet. Another job with the same labels may use it. This job then gets a different VM",
			"wait 2 minutes. Then read the log of the VM (jobvm logs VM_NAME) and run jobvm doctor --stage first-job (gcp.boot-failures)")
	case LaunchFail:
		return explainFail(r)
	case LaunchSkip:
		if r.Reason == string(Exists) && r.text("forge") == "gitlab" {
			return gitlabCanRun(r)
		}
		return explainSkip(r)
	case VMBootFailure:
		why2 := cmp.Or(r.text("refusal_reason"), r.text("loader_reason"), r.text("signature"), r.Reason)
		return why("the VM of the job did not start its runner: "+why2,
			cmp.Or(r.step("refusal_next"), "run jobvm doctor --stage first-job and do the fix of gcp.boot-failures"))
	case RunnerRefused:
		w, _ := explainDenied(r)
		w.Reason = "the runner stopped the job. " + w.Reason
		return w, true
	case ProvisionFailed:
		reason := "JobVM made no runner for the job (" + cleanText(r.Reason) + ")"
		if d := r.text("detail"); d != "" {
			reason += ": " + d
		}
		next := nextErrors
		switch Reason(r.Reason) {
		case Quota:
			next = "run jobvm quota plan"
		case NoCapacity:
			next = "remove type=, family= or region= from the label"
		}
		return why(reason, next+". Then run the job again")
	case JobDead:
		return explainDead(r, all)
	}
	return Why{}, false
}

// gitlabCanRun is the Why of a GitLab job with a VM.
func gitlabCanRun(r *Record) (Why, bool) {
	vm := cmp.Or(cleanText(r.VM), "of the job")
	return Why{Code: r.Reason, CanRun: true, Reason: "JobVM made the VM " + vm + ". The job can run now: JobVM learns the start of a GitLab job only at its end",
		Next: "open the job on GitLab: its page has the state"}, true
}

func explainDenied(r *Record) (Why, bool) {
	w := Why{Code: string(Denied), Reason: "JobVM refused the job", Next: "check allowed_owners and the runs-on label of the job"}
	switch d := r.text("why"); {
	case d == "":
	case d == "owner not allowed":
		w.Reason, w.Next = "the owner of the repository is not in allowed_owners", "add the owner to allowed_owners in main.tf and apply. Then run the job again"
	case d == "guard cannot decide":
		w.Reason, w.Next = "GitHub did not answer when JobVM checked the public repository", "wait 10 minutes: the controller asks GitHub for the webhook again"
	case d == "public repository not allowed":
		w.Reason, w.Next = "JobVM refuses a public repository that is not in allowed_public_repos", "use a private repository, or read the rules for public repositories, add the repository to allowed_public_repos and apply. Then run the job again"
	default:
		w.Reason, w.Next = "JobVM refused the job: "+d, docsurl.Links("read the rules for public repositories (docs/security.md)")
	}
	return w, true
}

func explainFail(r *Record) (Why, bool) {
	w := Why{Code: "launch_" + r.Reason}
	switch Reason(r.Reason) {
	case Quota:
		w.Reason, w.Next = "a quota of the project is full", "run jobvm quota plan. JobVM tries again by itself"
	case NoCapacity:
		w.Reason, w.Next = "the cloud has no free machine of this type now", "wait: JobVM tries again. For more machine types, remove type=, family= or region= from the label"
	case NotOffered:
		w.Reason, w.Next = "the zones of the install do not have this machine type", "use another type= or family= in the label"
	default:
		w.Reason, w.Next = "the launch failed at the step "+cmp.Or(r.text("step"), "insert"), "wait: JobVM tries again. After 5 minutes, "+nextErrors
		if p := r.text("missing_permission"); p != "" {
			w.Reason, w.Next = "the GitHub App has no permission "+p, cmp.Or(r.step("fix"), nextErrors)
		} else if r.text("rate_limited") == "true" {
			w.Reason, w.Next = "the GitHub API limit of the App is used up", "wait: JobVM tries again after the reset (at most 1 hour)"
		}
	}
	return w, true
}

func explainSkip(r *Record) (Why, bool) {
	why := func(reason, next string) (Why, bool) { return Why{Code: r.Reason, Reason: reason, Next: next}, true }
	switch Reason(r.Reason) {
	case JobGone, JobEndedAfterInsert:
		return done, true
	case Exists:
		return why("the VM of the job exists", "wait 2 minutes. Then run jobvm doctor --stage first-job")
	case Held:
		return why("an operator set the install to "+cmp.Or(r.text("mode"), "draining or paused")+": it starts no new job",
			"read who did it (jobvm control status), then run jobvm control set-mode active --reason TEXT")
	case SpendLimit:
		return why("the spend limit is reached ("+cmp.Or(r.text("limit_kind"), r.text("limit"), "limit")+")", "run jobvm spend status. Then wait for the new period, or set a larger limit in main.tf and apply")
	case CapWait:
		limit := cmp.Or(r.word("cap"), "a cap")
		switch limit { // the names in main.tf
		case "fleet":
			limit = "max_vms of the fleet"
		case "fork":
			limit = "fork_max_concurrent"
		}
		next := "wait: the job starts when another job ends. For more jobs at the same time, set a larger " + limit + " in main.tf and apply"
		if limit == "license" {
			next = "wait: the job starts when another job ends. See jobvm license status"
		}
		return why("the install is at its limit "+limit, next)
	case LicenseCountWait:
		return why("the controller counts the running jobs for the license limit", nextWait)
	case Brake:
		return why("JobVM starts only one VM at a time, because the last VMs got no job from GitHub", "check https://www.githubstatus.com. "+nextWait)
	case QuotaWait, QuotaWaitDelayed:
		reason := "a quota of the project is full"
		if q := r.text("quotas"); q != "" {
			reason += " (" + quotaname.Text(q) + ")"
		}
		if r.text("never_fits") == "true" {
			return why(reason+", and one VM needs more than the limit", "use a smaller cpu=, or ask for a larger quota (jobvm quota plan)")
		}
		return why(reason, "wait: the job starts when other VMs end. For a larger quota, run jobvm quota plan")
	case ImageWait:
		return why("Google Cloud refused the access to the runner image "+r.text("image"), "wait: JobVM tries again for some minutes. Then check that the controller service account can use the image (jobvm doctor, gcp.image-aliases)")
	case MaxParallel:
		return why("the matrix is at its strategy.max-parallel ("+cmp.Or(r.text("max_parallel"), "limit")+")", nextWait+" when a job of the matrix ends")
	case ParallelLaunch:
		return why("another try of JobVM already starts the VM of the job", "wait 2 minutes, then look again. After 5 minutes, "+nextErrors)
	case ZoneSilent:
		return why("the VM of the job is in a zone of Google Cloud that does not answer ("+cmp.Or(r.text("silent_zone"), "zone")+"), and the job can use no other zone",
			"wait: the job starts when the zone answers. To use more zones, remove `zone=` from runs-on, or add zones in main.tf and apply")
	case SwapSpared, CountedElsewhere:
		return why("another runner with the same labels is free for the job", nextWait+". After 10 minutes, "+nextErrors)
	case Prestart:
		return why("a VM that JobVM started early takes the job", nextWait)
	}
	return Why{}, false
}

func explainDead(r *Record, all []Record) (Why, bool) {
	why := func(reason, next string) (Why, bool) { return Why{Code: r.Reason, Reason: reason, Next: next}, true }
	switch Reason(r.Reason) {
	case Permanent:
		if r.text("label_error") != "true" && r.text("boot_refusal") == "" {
			// A job over a spend limit gets no new launch.
			if i := slices.IndexFunc(all, func(x Record) bool {
				if x.Event != string(LaunchSkip) || x.Reason != string(SpendLimit) {
					return false
				}
				d := r.Time.Sub(x.Time)
				return d >= 0 && d <= sameLaunch
			}); i >= 0 {
				w, _ := explainSkip(&all[i])
				w.Next += ". Then run the job again"
				return w, true
			}
		}
		// The event of a controller since 1.2.1 has the text of a label
		// error. For an older one, the text is in a log line of the same
		// launch. That line has no origin value, so the text says where it
		// comes from.
		cause := r.text("detail")
		if i := slices.IndexFunc(all, func(x Record) bool {
			return x.Event == "" && strings.HasPrefix(x.Reason, "reconcile: launch error is permanent")
		}); cause == "" && i >= 0 {
			if cause = all[i].text("cause"); cause != "" {
				cause = "a log line (" + uncheckedNote + ") says: " + cause
			}
		}
		if r.text("label_error") == "true" {
			next := docsurl.Links("correct the label (docs/labels.md) and run the job again")
			if strings.Contains(cause, docsurl.URL("docs/labels.md")) {
				next = "correct the label and run the job again" // the cause has the address
			}
			return why("a label of the job is wrong"+semi(cause), next)
		}
		return why("the launch has an error that a new try cannot fix"+semi(cause), nextErrors+". Then run the job again")
	case RelaunchLimit:
		return why("JobVM stopped after "+cmp.Or(r.text("relaunches"), "all")+" new tries", nextErrors+". Then run the job again")
	case Expired:
		return why("the job waited longer than 24 hours", "run the job again")
	case Cancelled:
		return why("the job was cancelled before a runner took it", "run the job again")
	case EndedNoRunner:
		return why("the job ended before a runner took it", "open the job page on GitHub")
	}
	return Why{}, false
}

func semi(s string) string {
	if s == "" {
		return ""
	}
	return "; " + s
}

func colon(s string) string {
	if s == "" {
		return ""
	}
	return ": " + s
}

// lineWhys explains the log lines of the paths that write no event. The
// key is the start of the message.
var lineWhys = []struct{ msg, code, reason, next string }{
	{"launch: the job waits for a worker pool", "worker_pool_wait", "no worker pool of the label has a free place", "start a worker of the pool, or remove worker-pool= from the label"},
	{"scan: queued job with no record, refused", string(Denied), "JobVM refused the job", docsurl.Links("read the rules for public repositories (docs/security.md)")},
	{"scaleset: job refused", string(Denied), "JobVM refused a job of this run", docsurl.Links("read the rules for public repositories (docs/security.md)")},
	{"scaleset: repository may not use the fleet", string(Denied), "the repository is not in the list of the fleet", "add the repository to allowed_repos of the fleet in main.tf and apply"},
	{"scaleset: job not acquired, the guard cannot decide", string(Denied), "GitHub did not answer when JobVM checked the repository", "wait: JobVM tries again"},
	{"webhook: enqueue", string(Error), "the controller could not put the job in its queue", "wait 10 minutes: the controller asks GitHub for the webhook again"},
	{"webhook: owner not allowed", string(Denied), "the owner of the repository is not in allowed_owners", "add the owner to allowed_owners in main.tf and apply. Then run the job again"},
	{"webhook: job refused", string(Denied), "JobVM refused the job", docsurl.Links("read the rules for public repositories (docs/security.md)")},
	{"launch: GitHub rate limit", "rate_limit", "the GitHub API limit of the App is used up", "wait: JobVM tries again after the reset (at most 1 hour)"},
	{"task: wait, will retry", "wait", "the launch waits and tries again", "wait 5 minutes. Then run jobvm doctor --stage deployed"},
	{"task: failure, will retry", string(Error), "the launch failed and tries again", nextErrors},
}

func explainLine(r *Record) (Why, bool) {
	for _, l := range lineWhys {
		if strings.HasPrefix(r.Reason, l.msg) {
			return Why{Code: l.code, Reason: l.reason + colon(r.text("cause")), Next: l.next}, true
		}
	}
	return Why{}, false
}
