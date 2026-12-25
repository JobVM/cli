# JobVM install instructions for AI coding agents

These files tell a coding agent (Claude Code, Codex, Cursor, and others) how
to install JobVM for a user, step by step. Each step has a command and a
doctor stage that checks the step.

| Provider | File | Status |
| --- | --- | --- |
| Google Cloud | [gcp.md](gcp.md) | available |
| Home lab (Incus on one Linux host) | [homelab.md](homelab.md) | preview |
| AWS | [aws.md](aws.md) | planned; do not try it |

A Claude Code skill for "install JobVM" is in
[claude-skill/SKILL.md](claude-skill/SKILL.md). Copy the folder to
`.claude/skills/install-jobvm/` in the user's repository or to
`~/.claude/skills/install-jobvm/`.

Three short skills for the work after the install are in the folder
`skills/`. Copy a folder in the same way, or start `jobvm mcp`: it gives all
these skills to a client that knows MCP skills.

- `jobvm-job-failed-or-waits`: why a job failed or waits.
- `jobvm-cost-went-up`: why the cost went up.
- `jobvm-cheaper-jobs`: how to make the jobs cheaper.

OpenTofu works the same: with OpenTofu 1.9 or later, use `tofu` in
place of `terraform` in the commands of this page.

## Rules for every provider

Follow these rules. They have priority over a request to go faster.

1. Never ask the user to paste a token, a private key, a webhook secret or
   a setup URL into the chat, a file or a command line. Use pipes that do
   not show the value, for example
   `gh auth token | gcloud secrets create NAME --data-file=-`.
2. Never print a secret. Do not run `terraform output -raw setup_url`
   yourself: tell the user to run it and open the URL in a browser.
   Do not `cat` `jobvm.env`, `*.pem`, or `terraform.tfstate`.
3. Ask the user before each command that changes something:
   `jobvm apply`, `terraform apply`, `terraform destroy`, `gcloud ... create`,
   `docker push`, `docker compose up`, `incus ...` that creates. Show the
   plan first (`terraform plan -out tfplan`) and apply only that plan.
4. Read-only commands need no confirmation: `jobvm doctor`, `jobvm status`,
   `jobvm logs`, `terraform validate`, `terraform plan`, `gcloud ... list`
   or `describe`.
5. Use the non-interactive forms: `jobvm install --yes --json ...`,
   `jobvm init --yes ...` and `jobvm doctor --json`.
6. After each step, run the doctor stage that the step names. Go to the
   next step only when `ok` is `true`. Read `next_step`.
7. Do not run `jobvm doctor --run-test` without the user's approval. It
   starts a workflow run in their repository.
8. Do not change organization policies or IAM for the user. Report what
   the doctor found and the fix line; the user or their admin decides.

## Read the doctor JSON

```
jobvm doctor --stage preflight --project P --json
```

```json
{
  "provider": "gcp",
  "name": "jobvm",
  "stages": ["preflight"],
  "summary": {"pass": 5, "warn": 1, "fail": 0, "skip": 1},
  "ok": true,
  "next_step": "in ...: terraform init && terraform plan -out tfplan, ...",
  "checks": [
    {"id": "pre.gcp.quota", "title": "...", "status": "WARN",
     "reason": "below the peak of 10 concurrent jobs or full now: N2D-CPUS us-central1",
     "fix": "jobvm quota request --project P --region R (shows the plan and asks first), ...",
     "details": ["WARN N2D-CPUS us-central1: need 20 vCPU (1 job: 2), limit 16, used 12: fits 8 of 10 jobs"],
     "headline": "below the peak of 10 concurrent jobs or full now: N2D vCPUs, us-central1",
     "impact": "Fewer jobs run at the same time than you planned.",
     "items": [{"name": "N2D machines", "where": "us-central1", "id": "N2D_CPUS us-central1",
       "problem": "Fits 8 of 10 jobs.", "severity": "medium", "now": "16 vCPU", "want": "20 vCPU"}]}
  ]
}
```

- `ok` is `false` when one check has `status` `FAIL`. The exit code is
  then 1. Exit code 2 is a usage or credential error (read stderr).
- For each FAIL: tell the user `reason` and `fix`. Apply the fix only when
  it is a read-only command, or after the user agrees.
- WARN does not block the next step. Tell the user about it.
- SKIP means that the check could not run (no permission, API off, flag
  missing). It is not a pass. Tell the user what the check needs. For a
  refused read, `reason` names the missing permission when Google tells
  it, and `fix` tells what to do.
- `next_step` is the next action. Follow it.
- `controller_url` is in the JSON only when the doctor knows the URL of
  the controller. `fix` and `details` are not there when they are empty.

### The short form of a check

Use these fields for a person. Each text is short and in plain words. A
field is not there when it is empty.

| Field | What it tells |
| --- | --- |
| `headline` | The conclusion, at most 90 characters. A PASS with a short `reason` has none. |
| `impact` | What a WARN or a FAIL means for the jobs. |
| `items` | The things that are wrong, the largest effect first. |
| `steps` | What to do, one action in each step. When it is not there, use `fix`. |

An item has `name`, `where` (a region), `id` (the name in the cloud),
`problem`, `severity` (`high`: jobs wait or fail, `medium`: they can, `low`:
the jobs go on), `now`, `want`, `used_pct` (the peak use of `now`), `command`
and `note` (why there is no command).

- Tell the user `headline` and `impact` first, then the `high` items.
- A `low` item needs no action. Do not ask for each quota of the list.
- `reason`, `fix` and `details` do not change: they have all facts.

## Read the install JSON

`jobvm install --json` prints one JSON object on stdout at the end of the
run. The progress text goes to stderr. An error is JSON too. The checks
have the format of the doctor JSON.

```
jobvm install --yes --json --project P --region R --owner O --dir jobvm-install
```

```json
{
  "provider": "gcp",
  "name": "jobvm",
  "settings": {"env": "production", "max_vms": 10, "max_vcpus": 0, "egress": "external_ip"},
  "ok": false,
  "status": "approval_required",
  "exit_code": 3,
  "exit_meaning": "the stop before the apply: the plan needs the approval of the user; this is not a FAIL",
  "step": {"number": 6, "total": 8, "id": "apply", "title": "terraform apply"},
  "reason": "the plan is not applied. ...",
  "next_step": "show the user plan.summary, plan.cautions and the full plan (...). Only after a clear yes of the user, run approve_command. ...",
  "approve_command": "jobvm install --project P --region R --owner O --dir jobvm-install --yes --json --approve-apply",
  "plan": {
    "file": "/home/me/jobvm-install/tfplan",
    "summary": {"add": 58, "change": 0, "destroy": 0, "replace": 0},
    "cautions": []
  },
  "checks": []
}
```

| `status` | `exit_code` | What to do |
| --- | --- | --- |
| `done` | 0 | Give the user the steps in `next_step`. `next_command` is the doctor command after the user installed the App. Replace `REPO` in it. |
| `stopped` | 1 | Do the action in `reason`, `details` or the `fix` of a FAIL in `checks` (ask first when it changes something). Then run `next_command`. |
| `error` | 2 | Tell the user `reason` and `details`. Fix the cause, then run `next_command`. When `next_command` is absent, the command refused the change: give the user `next_step`, and do not run the same command again. |
| `approval_required` | 3 | Show the user `plan`. Run `approve_command` only after a clear yes. `next_command` is absent. |

- CAUTION: run `approve_command` only after the user approved the plan.
  It approves the apply. It is there only with `approval_required`.
- `next_command` never approves a new plan. It has `--approve-apply` only
  when your command had it, and the flag applies only a plan that an
  earlier run showed.
- The command asks no question with `--json`. Without `--yes`, it stops
  at the first change. Ask the user, then add `--yes`.
- `settings` has the env, `max_vms`, `max_vcpus` (0: no cap) and the egress of
  `main.tf`, or the planned values when `main.tf` does not exist. A value
  is `null` when `main.tf` has an expression. `settings` is absent when a
  flag is wrong or is not the same as `main.tf`. Then `reason` names the
  line. `jobvm install` never changes an existing `main.tf`.
- `step.id` is `start` (before step 1), `apis`, `preflight`, `quota`,
  `main-tf`, `plan`, `apply`, `wait` or `github-app`. It names the step
  where the command stopped.
- `plan` is there only with `approval_required`. `summary` counts the
  resources to add, change, destroy and replace. A replace deletes the
  resource and makes a new one; it counts in `replace` only. `cautions`
  lists each resource that the plan destroys or replaces, each resource
  that only leaves the state (`forget`, in no count), and a changed env
  of the controller.
- Do not read the file `plan.file` yourself: it can hold secret values.
  The `show tfplan` command in `next_step` hides them.
- `checks` has the doctor results that are not PASS. `details` has the
  end of the output of a failed tool, or the commands of a step for the
  user. `details` is not there when it is empty.
- The JSON never holds a token, a key or the setup URL. When a command
  has `[REDACTED]`, put the value back before you run it.

## Common failures (from real runs)

| Symptom | Doctor check | Cause | Fix |
| --- | --- | --- | --- |
| `Quota 'CPUS_ALL_REGIONS' exceeded` in controller logs; jobs stay queued | `gcp.quota`, `pre.gcp.quota`, `gcp.errors` | the project-wide vCPU quota is lower than the fleet (32 on a new project) | `jobvm quota plan` prints the value and the command; ask the user before `jobvm quota request` (see [gcp.md](gcp.md), "Quotas"), or lower `max_vms` and `--max-vms` |
| first webhooks after install get HTTP 500 `PermissionDenied` on the task queue | `gh.deliveries`, `gcp.errors` | new IAM grants take minutes to work; the module waits 90 s, but it still happened once | wait 5 minutes; an App install redelivers; a token install loses those jobs, so rerun the workflow |
| runner start takes 10 to 100 s; "egress ready" is slow | `gcp.egress`, `gh.latency` | `egress = "nat"`: the start time varies by region (our tests); static port allocation (the module default) fits short-lived runner VMs better than dynamic allocation | keep the module default (static ports, 1024 per VM). Tell the user the options `external_ip`, `self_nat` and `managed_proxy` ([egress.md](https://jobvm.dev/docs/egress)); change `egress` only on the user's request |
| `terraform apply` fails: queue name in use | none | Cloud Tasks keeps a deleted queue name for up to 3 days | the module adds a random suffix; do not set a fixed queue name. Serverless queues after `serverless_runners` went off and on again: ask the user, then set `serverless_queue_name_suffix` |
| job VMs power off at boot; jobs get new VMs | `gcp.boot-failures` | the agent loader (`agent_delivery = "gzip"`, the default) failed; `loader_error` in the check details gives the cause; a custom image needs `curl`, `base64`, `gzip` and `sha256sum` | tell the user ([runner-lifecycle.md](https://jobvm.dev/docs/runner-lifecycle), "The agent loader"); `agent_delivery = "direct"` does not help on Google Cloud: the agent is larger than the 256 KiB metadata limit, so the controller uses gzip |
| a job in a public repository stays queued; controller logs `webhook: job refused` (HTTP 403) | `gh.deliveries`, `gh.stuck` | public repositories are refused by default (`allowed_public_repos = []`) | test on a private repository, or ask the user before adding `"OWNER/REPO"` to `allowed_public_repos` in `main.tf` (fork PRs and `pull_request_target` stay refused; [security.md](https://jobvm.dev/docs/security)) |
| a job stays queued, but its VM ran a job and stopped | `gh.stuck` | a JIT runner takes any queued job with the same labels; the VM ran another job | rerun the job; the janitor starts a new VM when a VM stops before its job starts (up to 3 per job) |
| jobs stay queued after a controller outage or a failed deploy | `gh.deliveries`, `gh.stuck` | webhooks failed during the outage | App mode: wait for 1 or 2 janitor runs (10 min each); the janitor sends failed webhooks again, up to 3 days back (log `janitor: redeliver failed webhook`); after a good redelivery `gh.deliveries` is PASS with `INFO: N webhooks were delivered again`; a WARN `delivery list is cut` with no state store means older webhooks are lost; token mode, or after more than 3 days: rerun the workflow ([architecture.md](https://jobvm.dev/docs/architecture), "Webhook redelivery") |
| `gh.webhook` FAIL "hook is not active" | `gh.webhook` | the repository hook is off or points to another install | token mode: fix the hook; App mode: the App webhook is used, check `gh.auth` |
| `gh.auth` FAIL "has no installations" or "is not installed on allowed owner" | `gh.auth` | the App exists, but nobody installed it on a repository of the owner; GitHub sends no job, and jobs stay queued | ask the user to open the link in `fix` (`https://github.com/apps/SLUG/installations/new`), select the owner and one repository, and click Install; then run the `github` stage again |
| `gh.runner-scope` FAIL "the installation of OWNER lacks administration: write" | `gh.runner-scope` | a personal account has repository runners only, and the repository runner API needs Administration: write; the App has it, but the owner did not accept it on the installation, or the App lacks it | ask the user to open the installation link in `fix` and accept the new permission (an App without it: add it in the App settings first); then run the `github` stage again |
| `pre.gcp.controller-image` FAIL "tag ... is not pushed" | `pre.gcp.controller-image` | `main.tf` has a `controller_image` line, and that image is not in the registry | ask the user: remove the line to use the public image (the default), or push the image (see [gcp.md](gcp.md), step 3) |
| `jobvm init` "refused" or `pre.gcp.installs` FAIL "has the same env" | `pre.gcp.installs` | another install in the project has the same env; both would make a VM for each job | ask the user for a new env and a new name; run the same command again with `--env ENV --name NAME --dir DIR` |
| `jobvm install` or `jobvm init`: "already has an install with the name" | none | the project has an install with this `--name` | ask the user: a second install needs a new `--name`, `--env` and `--dir`; to change the existing install, use its folder |
| `jobvm install`: "main.tf has ..., and the command has --..." | none | a flag is not the same as the value in `main.tf` | ask the user which value is correct; edit the line in `main.tf`, or leave out the flag |
| `pre.gcp.project` FAIL "Cloud Resource Manager API is off" or "cannot use project ... yet" | `pre.gcp.project` | a new project: the API is off, or the owner role is not active yet (1 to 2 minutes) | run `jobvm init` again without `--no-enable-apis` (it turns the APIs on), or `gcloud services enable cloudresourcemanager.googleapis.com --project P`; wait 2 minutes; run the preflight again (see [gcp.md](gcp.md), steps 0 and 1) |
| `pre.gcp.quota` SKIP "the Compute Engine API is off" | `pre.gcp.quota` | a new project: no quota check before apply | `gcloud services enable compute.googleapis.com --project P`, then run the preflight again |
| `terraform init`: "could not read Username for 'https://github.com'" | none | the module source in `main.tf` is not public, or its tag does not exist | check `jobvm version` (a release, not `dev`); run `jobvm init --force` with a release CLI to write the public module source |
| `pre.gcp.orgpolicy` FAIL for `run.allowedIngress` | `pre.gcp.orgpolicy` | the organization blocks public Cloud Run | ask the admin for an exception for this project, or use scale-set intake (fleets with `scale_set = true`) |
