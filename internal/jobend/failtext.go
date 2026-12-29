// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"regexp"
	"slices"
	"strconv"

	"github.com/jobvm/cli/internal/events"
)

// failTexts has the reason and the next step of each failure class. The
// text of OOMKill is in events.ExplainEnded.
var failTexts = map[Class][2]string{
	RunnerLost:     {"the VM stopped during the job", "run the job again"},
	RunnerCrashed:  {"the GitHub runner program stopped before the job ended", "run the job again"},
	Preempted:      {"the cloud took the spot VM back during the job", "run the job again. For a VM that the cloud does not take back, use spot=on-demand in the label"},
	VMNeverStarted: {"the job ended before a runner took it", "run jobvm doctor --stage deployed and do the fix of each FAIL. Then run the job again"},
	BootFailure:    {"the VM of the job did not start its runner", "run jobvm doctor --stage first-job and do the fix of gcp.boot-failures. Then run the job again"},
	DiskFull:       {"the VM had no free disk space", "use a larger disk= in the label. Then run the job again"},
	NetworkGitHub:  {"the runner or the job could not reach GitHub", "see https://www.githubstatus.com. Then run the job again"},
	MaxHours:       {"the VM was at its time limit max-hours", "use a larger max-hours= in the label, or make the job shorter"},
	JobFault:       {"a step of the job failed. The cause is in the job, not in JobVM", "read the output of the failed step"},
	Cancelled:      {"the job was cancelled, or it was at its timeout-minutes", "see who cancelled it on the page of the job"},
}

// crashText is the text of RunnerCrashed from the job.failure event r. The
// detail runner_crash is the exit code of the GitHub runner program (none: not
// known). The text tells only what the event proves: a program that stops with
// an error can have its cause in the job or in the network, and a step can send
// the kill signal too.
func crashText(r events.Record) [2]string {
	t := failTexts[RunnerCrashed]
	code := r.Number("runner_crash")
	exit := " (exit code " + strconv.FormatInt(code, 10) + ")"
	full, _ := r.Details["disk_full"].(bool)
	switch code {
	case 0:
	case exitKill:
		t[0] = "a kill signal stopped the GitHub runner program during the job" + exit
		t[1] += ". When it occurs again, look for a step that stops processes"
	case 132, 133, 134, 135, 136, exitSegfault: // the signals of a program fault
		t[0] = "the GitHub runner program crashed" + exit
		if code == exitSegfault && !full && r.Number("oom_kills") == 0 {
			t[0] += ". It is not a fault of the cloud or of the job"
		}
	default:
		t[0] = "the GitHub runner program stopped with an error" + exit
	}
	if full {
		t[0] += ". The disk was full too"
	}
	return t
}

// timeLimit is the text of a job that GitHub ended at its timeout-minutes.
var timeLimit = [2]string{"the job was at its time limit (timeout-minutes)", "make the job shorter, or use a larger timeout-minutes in the workflow"}

// WhyFailed tells why a job failed: events.ExplainEnded, or else the class
// and the conclusion of its newest job.failure event. rs are the records of
// the job, newest first. ok is false when no event tells a cause. A memory
// kill that is not the cause is an additional fact in the reason.
func WhyFailed(rs []events.Record) (w events.Why, ok bool) {
	if w, ok := events.ExplainEnded(rs); ok {
		return w, true
	}
	i := slices.IndexFunc(rs, func(r events.Record) bool { return r.Event == string(events.JobFailure) })
	if i < 0 {
		return events.Why{}, false
	}
	class, conclusion := Class(rs[i].Reason), events.Conclusion(rs)
	if class == OOMKill {
		class = JobFault // the kill is not the cause
	}
	if class == JobFault && conclusion == "cancelled" {
		class = Cancelled
	}
	t, ok := failTexts[class]
	if class == RunnerCrashed {
		t = crashText(rs[i])
	}
	if class == JobFault || class == Cancelled {
		// These classes do not tell a time limit or a job that did not start.
		switch conclusion {
		case "timed_out":
			t = timeLimit
		case "startup_failure":
			ok = false
		}
	}
	if !ok {
		return events.Why{}, false
	}
	w = events.Why{Code: string(class), Reason: t[0], Next: t[1], Unchecked: rs[i].Unchecked}
	if class == JobFault && t == failTexts[JobFault] {
		if s := outputCommand(rs[i]); s != "" {
			w.Next += ": `" + s + "`"
		}
	}
	if s := events.KillFact(rs); s != "" {
		w.Reason += ". " + s
	}
	return w, true
}

// outputCommand prints the output of the failed steps of a GitHub job. "": the
// job is not of GitHub, or its repository is not known.
func outputCommand(r events.Record) string {
	id, err := strconv.ParseUint(r.JobID, 10, 64)
	if forge, _ := r.Details["forge"].(string); err != nil || id == 0 || forge != "" && forge != "github" || !pageRepoRE.MatchString(r.Repo) {
		return ""
	}
	return "gh run view --job " + strconv.FormatUint(id, 10) + " --repo " + r.Repo + " --log-failed"
}

var (
	pageRepoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	pageHostRE = regexp.MustCompile(`^[A-Za-z0-9.-]+$`)
)

// JobPage is the address of the job on GitHub, or "" when a part of it is
// not known. host is the GitHub host of the install.
func JobPage(host string, r events.Record) string {
	run, err1 := strconv.ParseUint(r.RunID, 10, 64)
	job, err2 := strconv.ParseUint(r.JobID, 10, 64)
	if err1 != nil || err2 != nil || run == 0 || job == 0 || !pageRepoRE.MatchString(r.Repo) || !pageHostRE.MatchString(host) {
		return ""
	}
	return "https://" + host + "/" + r.Repo + "/actions/runs/" + strconv.FormatUint(run, 10) + "/job/" + strconv.FormatUint(job, 10)
}
