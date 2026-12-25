# Install JobVM on Google Cloud (instructions for AI agents)

Read [README.md](README.md) first: the safety rules and the doctor JSON
format apply to every step here.

The result in the user's project: a Cloud Run controller, a Cloud Tasks
queue, a runner subnet, a cache bucket, and a GitHub App. By default,
each runner VM gets an external IP with no inbound traffic (see
[egress.md](https://jobvm.dev/docs/egress) for the other egress modes). Each GitHub Actions job with
`runs-on: jobvm/...` gets a fresh VM.

OpenTofu works the same: with OpenTofu 1.9 or later, use `tofu` in
place of `terraform` in the commands of this page.

## Inputs to collect

Ask the user for these values. Ask one question at a time.

| Value | Example | Default |
| --- | --- | --- |
| Google Cloud project ID | `acme-ci-prod` | `gcloud config get-value project` (confirm it) |
| Region | `europe-west4` | `us-central1` |
| GitHub owner (organization or user) | `acme` | none |
| Auth mode | `app` | `app`. Use `token` only for a short test. Token mode needs the manual steps: `jobvm install` makes a GitHub App only. |

Do not ask about other settings. They have safe defaults. The settings
that most installs decide are at the top of
[../knobs.md](https://jobvm.dev/docs/knobs#start-here). Change a setting only when the
user asks for it. For a new install, use the flags `--env`, `--max-vms`,
`--max-vcpus` and `--egress` of `jobvm install` and `jobvm init`. When
the user asks for a production setup, show the user [../golden-setup.md](https://jobvm.dev/docs/golden-setup)
and change only the knobs that the user selects.

## Tools that must exist

```
gcloud --version
git --version
terraform version        # Terraform 1.9 or later; or tofu version (OpenTofu 1.9 or later)
jobvm version            # a release CLI, not "dev"
gh auth status           # for the github and first-job stages
```

When `jobvm` is missing, tell the user to run the installer of the
latest release (Linux and macOS; it checks `SHA256SUMS`, and the cosign
signature when `cosign` is on PATH, and puts `jobvm` in `~/.local/bin`):
`curl -fsSL https://github.com/jobvm/cli/releases/latest/download/install.sh | sh`.
On Windows, or to do each step by hand, tell the user to download the
archive for the system from <https://github.com/jobvm/cli/releases> and
to verify `SHA256SUMS` with cosign (the README of `jobvm/cli`, "Verify a
download"). With Go, `go install github.com/jobvm/cli/cmd/jobvm@vX.Y.Z`
also gives a release CLI. Ask before you install a tool.

Credentials: `gcloud auth application-default login` (the user runs it; it
opens a browser). The doctor uses Application Default Credentials, or
`gcloud auth print-access-token` when ADC is not set up. Without ADC, the
preflight check `pre.gcp.project` gives WARN: a manual `terraform` or
`tofu` run needs ADC. `jobvm install` works without ADC. It puts a gcloud
token in `GOOGLE_OAUTH_ACCESS_TOKEN` for its `tofu` or `terraform` child
process only. It does not print the token or write it to a file.

## The short path: `jobvm install`

`jobvm install` does steps 1 to 5 of the manual path in one command. It
turns on the APIs, runs the preflight, reads the quotas, writes
`main.tf`, runs `init` and `plan`, applies after an approval, and waits
for the controller. It uses `terraform` when it is on PATH, else `tofu`
(OpenTofu). To select the tool, use `--iac terraform` or `--iac tofu`.
It never sends a quota request, and it never prints the setup URL.
It installs with a GitHub App only. For token mode, use the manual
steps.

Before you run it, tell the user the changes: the APIs that it turns on
(free), the folder `jobvm-install`, creating the state bucket when
`--state-bucket` is given and the bucket does not exist, and an apply
after the plan. Ask one time. After a yes:

1. Run the command with `--yes`:
   ```
   jobvm install --yes --json --project PROJECT --region REGION --owner OWNER \
     --dir jobvm-install
   ```
   With `--json`, stdout has one JSON object at the end of the run
   ([README.md](README.md), "Read the install JSON"). The progress text
   goes to stderr.
   The command writes the largest `max_vms` that the quotas can run now,
   at most 10, and a smaller boot disk when the disk quota is the limit.
   Tell the user the values of `settings` and the lines of the quota step.
   Add `--state-bucket BUCKET` for a production install. When the user asks
   for a limit of runner VMs or vCPUs, or for another egress mode, add
   `--max-vms N`, `--max-vcpus N` or `--egress MODE`.
2. The command stops with exit code 3 before the apply. `--yes` does
   not approve the apply. The JSON has `"status": "approval_required"`.
   Show the user `plan.summary` (the number of resources to add, change,
   destroy and replace) and each line of `plan.cautions`. Ask: "Apply
   this plan?"
3. Only after a clear yes, run `approve_command`: the same command with
   `--approve-apply`. The command plans again. When the new plan is not
   the plan that the user saw (also a changed value), it stops and shows
   the new summary. Then go back to step 2. `--approve-apply` never
   applies in a folder where no earlier run showed a plan.
4. The command waits for the `deployed` stage (up to 10 minutes) and
   prints the next steps. It stops at once on a FAIL that waiting does
   not fix: `gcp.installs`, `gcp.sa-controller`, `gcp.sa-runner`, and
   `gcp.run` "not found". Give the user the steps of the GitHub App
   (manual step 6). Do not run the `output -raw setup_url` command
   yourself. Do not run `jobvm install` in a terminal that you control
   (tmux, a pty) to open the setup page: that step is for the user. With
   `--no-browser` or `JOBVM_NO_BROWSER=1`, the command opens no page.
5. After the user installed the App, do manual step 6 (the `github`
   stage) and manual step 7 (the first job).

When the command stops with exit code 1, read `reason`, `details` and
`checks`. They name the step for the user or the FAIL to fix. Without
`--json`, read the last lines of the text. Do that step (ask first
when it changes something), then run the same command again. It reads
the state and skips the done steps. Exit code 2 is an error; report it.
Exit code 3 is the stop before the apply: the plan needs the approval
of the user (step 2). Exit code 3 is not a FAIL.

To change an install later, edit `main.tf`, then run
`jobvm apply --dir jobvm-install --json`. It stops with exit code 3. Show
the user `plan.summary` and `plan.cautions`. Only after a clear yes, run
`approve_command`: it has the fingerprint of the plan. Run it only in the
folder of the user's own install: a `main.tf` is code.

When a job waits in the queue or fails, read
[../troubleshooting.md](https://jobvm.dev/docs/troubleshooting).

A release CLI uses the public module, the public controller image and
the bundles of its release: there is nothing to build. When
`jobvm version` says `dev`, the CLI is a build from source. Then ask
the user to install a release CLI.

## Manual steps

Use these steps when the user wants to run each command, or when
`jobvm install` cannot do a step.

### 0. A new project only

Wait 1 to 2 minutes after `gcloud projects create`. Before that, the doctor can get HTTP 403
for an owner (measured on 2026-11-26 in a fresh install).
A new project has most APIs off. `jobvm init` turns them on in step 1.

### 1. Write the install files

Run `jobvm init` in the folder that will hold the install folder:

```
jobvm init --yes --provider gcp --project PROJECT --region REGION \
  --owner OWNER --auth app --dir jobvm-install
```

A release CLI writes the public module of its own release
(`git::https://github.com/jobvm/terraform-google-jobvm.git?ref=vX.Y.Z`).

`jobvm init` does these steps before it writes a file. It tells the
user what it does:

1. It checks the module source. A source that `terraform init` cannot
   read stops init with the fix (`--module-source PATH`, relative to
   `--dir`). Init writes nothing.
2. It turns on the APIs of the install (19, for example Compute
   Engine, Cloud Run, Cloud Tasks, Cloud Scheduler, Secret Manager,
   Artifact Registry, Cloud Quotas). This is free. It waits until Google
   shows them as on (up to 3 minutes). Tell the user before you run
   init: this changes the project. When the user does not want it, add
   `--no-enable-apis`; init then prints the `gcloud services enable`
   command.
3. It checks for another install with the same env (`pre.gcp.installs`).
4. The quota pre-check: it reads the quotas and prints "this project can
   run N parallel default jobs now (first limit: QUOTA)", the quotas that
   do not pass, and the `jobvm quota request` commands. Tell the user
   these lines. When N is smaller than the planned peak (default 10),
   ask the user one question: "Start with settings that fit the quotas
   now (`--fit-quotas`), ask Google for more quota, or both?" See
   "Quotas" below.
5. It writes the files and runs the preflight stage (step 2).

For a production install, ask the user for a GCS bucket for the
Terraform state, and add `--state-bucket BUCKET`. The state holds
secrets, and a local state is lost with the folder. Add
`--create-state-bucket` only when the user says yes to a new bucket. See
[cli.md](https://jobvm.dev/docs/cli), "Remote state (production)".

- Output: `jobvm-install/main.tf` and `jobvm-install/.gitignore`.
- `main.tf` sets `project_id`, `region`, `allowed_owners` and
  `vendor_telemetry = true`. The knobs block
  lists the most used variables as comments. To turn a knob on, remove
  `# ` in front of its line. To set another variable (all:
  [../knobs.md](https://jobvm.dev/docs/knobs)), add a line `NAME = VALUE` to the module
  block.
- `main.tf` has `max_vms = 10` (the fleet cap; a job over the cap
  waits in the queue). `--max-vms N` writes N; `--max-vms 0` writes no
  cap. `--fit-quotas` (and `--egress`, `--disk-gb`) also write
  `max_vms`, `egress` and `disk_default_gb`. Use `--force` to write the
  files again.
- Token mode adds `github_auth = { secret_id = "jobvm-github-token" }`.
  Then tell the user to run (it does not show the token):
  `gh auth token | gcloud secrets create jobvm-github-token --data-file=- --project=PROJECT`

### 2. Check the project before the install

```
jobvm doctor --stage preflight --project PROJECT --region REGION --json
```

A release CLI writes no `controller_image` line: the module uses the
public JobVM image. When `main.tf` has a `controller_image` line (the
user gave `jobvm init --controller-image`), add
`--controller-image IMAGE` with the same value, and read step 3.

An install name other than `jobvm` (`jobvm init --name`) needs
`--name NAME` in each `jobvm doctor` and `jobvm quota` command. The
next steps that `jobvm init` prints have it.

Doctor stage: `preflight`. It checks project access, billing, APIs, the
user's IAM permissions for apply, organization policies, quotas and the
controller image.

- `pre.gcp.controller-image` FAIL: do step 3, then run step 2 again.
- `pre.gcp.iam` FAIL: the user needs more IAM. See "IAM for apply" below.
  Do not grant roles yourself.
- `pre.gcp.orgpolicy` FAIL: report the constraint and the fix line. Change
  the input that the fix names (region, egress, images), or stop.
- `pre.gcp.apis` WARN: an API is off. Run the `fix` command (it is the
  same as `jobvm init` without `--no-enable-apis`), wait 1 minute and run
  step 2 again.
- `pre.gcp.quota` WARN: the planned peak (10 jobs) does not fit a quota.
  It is not a blocker. The reason tells how many parallel default jobs
  fit now. Tell the user the quota, the value to ask for and the command
  in `details`. See "Quotas" below.
- `pre.gcp.quota` FAIL: one default job does not fit. The install can run
  no job until Google raises the quota. Tell the user, and follow
  "Quotas" below.

### 3. The controller image

The default is the public image `ghcr.io/jobvm/controller`. The module
release pins its digest, and Cloud Run pulls it. There is nothing to
build or push. With `controller_image_proxy = true`, Cloud Run pulls the
same image through a remote repository in the project.

Do this step only when `main.tf` has a `controller_image` line. The
image must exist, and the version in it must be the CLI version.
`pre.gcp.controller-image` FAIL means that the image is not there. Tell
the user. Offer to remove the `controller_image` line, so that the
module uses the public image. Ask before you change `main.tf`.

Run step 2 again. `pre.gcp.controller-image` must be PASS.

### 4. Apply the module

```
terraform -chdir=jobvm-install init
terraform -chdir=jobvm-install plan -out tfplan
```

Show the plan summary to the user ("N to add, 0 to change, 0 to
destroy"). Apply only after the user agrees:

```
terraform -chdir=jobvm-install apply tfplan
```

Then:

```
jobvm doctor --stage deployed --project PROJECT --region REGION --tf jobvm-install --json
```

Doctor stage: `deployed`. Right after apply, `gcp.janitor` can be WARN
(no run yet) and `gcp.errors` can show the IAM propagation error. Wait 10
minutes and run the stage again before you act on them.

`gcp.egress-baseline` is WARN on a new install with the defaults: the
egress alert topic has no receiver, so nobody reads an alert. It does
not block the install. Tell the user. The user can set
`egress_alert_email` in `main.tf`.

`gcp.license` is WARN on a new install: the state is `none` in the
first-install grace. For 14 days the install runs at full speed with
warnings only. After that, an install with `license_enforce = true`
runs in degraded mode (2 runners) until it has a valid lease. The
default `license_enforce = false` gives warnings only
([../license.md](https://jobvm.dev/docs/license), "New installs"). Tell the user. Do not
ask for the license ID in the chat: it is a credential. The user sets
`license_id` in `main.tf` (the `license_id` line of the knobs block).

### 5. Check the cache bundle

With `release_base_url` (the default), the controller copies the cache
and collector bundles of its version from the public release at start.
When the gateway eBPF metrics are on, it also copies the gateway eBPF
binary `jobvm-ebpf-linux-amd64`.
A VM that starts before the copy ends has no cache in its first job.
Run `jobvm doctor --stage deployed --project PROJECT --region REGION` after some minutes. When `gcp.cache`
is PASS, do nothing more.

When the bundle stays missing (for example, the controller cannot reach
`github.com`), the user can copy the bundles from the release by hand.
Ask first. `X.Y.Z` is the CLI version (`jobvm version`):

```
gh release download vX.Y.Z --repo jobvm/terraform-google-jobvm \
  --pattern 'jobvm-cache-*.tar.gz' --pattern 'SHA256SUMS'
sha256sum --ignore-missing -c SHA256SUMS
gcloud storage cp jobvm-cache-x64.tar.gz jobvm-cache-arm64.tar.gz \
  gs://$(terraform -chdir=jobvm-install output -raw artifacts_bucket)/jobvm-cache/X.Y.Z/
```

`gcp.cache` must then be PASS. Only when the user set
`vm_collector = "jobvm"`, do the same for the files
`jobvm-otelcol-*.tar.gz` and the folder `jobvm-otelcol/X.Y.Z/`. With
the gateway eBPF metrics on, do the same for the file
`jobvm-ebpf-linux-amd64` and the folder `jobvm-ebpf/X.Y.Z/`.
`gcp.versions` must then show no missing bundle.

### 6. Create and install the GitHub App (auth mode app)

The user does this step in a browser. Tell the user:

1. Run `terraform -chdir=jobvm-install output -raw setup_url` in your own
   terminal. Do not paste the URL into this chat: it holds the setup token.
2. Open the URL in a browser that is signed in to GitHub as an owner of
   the account in `allowed_owners` (an organization or a personal
   account). The URL is valid for 24 h after the apply. The page
   selects the account from `allowed_owners`.
3. Read the permission list on the page, click "Create the GitHub App",
   then confirm on GitHub.
4. On the next page, click "Install the App on GitHub". On GitHub,
   select "Only select repositories", then select the repositories that
   will use JobVM. For the first-job test, choose a **private**
   repository: by default, the controller refuses jobs from public
   repositories (`allowed_public_repos = []`). Caution: do not select
   "All repositories" when another JobVM install uses the same
   account. Two JobVM installs on the same repository both start a VM
   for the same job.

The permissions follow `runner_scope` (default `auto`). An App for an
organization gets "Organization self-hosted runners: write" and no
"Administration". An App for a personal account gets "Administration:
write": GitHub has no organization runners for a personal account
([github-apps.md](https://jobvm.dev/docs/github-apps), "App permissions"). Tell the user this before
step 3.

With `setup_page = "auto"` (the default), the page goes off after the
first App. To add a second App, the user sets `setup_page = "on"` and
makes a new token ([github-apps.md](https://jobvm.dev/docs/github-apps), "Open the setup page again").

Then:

```
jobvm doctor --stage github --project PROJECT --region REGION --repo OWNER/REPO --json
```

Doctor stage: `github`. `gh.auth` must be PASS and show the installation
on OWNER. Without an installation on OWNER, `gh.auth` is FAIL and `ok`
is `false`: ask the user to install the App with the link in `fix`.
`gh.deliveries` can be WARN ("no deliveries in 24h") before the first
job.
`gh.checks-permission` WARN on an older App: tell the user to open the
link in `fix` or `details` and accept "checks: write". Do not block the
install on it.
`gh.workflow-run-event` WARN on an older App: tell the user to open the
link in `fix` and select "Workflow run". Do not block the install on it.

If the setup page says that the token expired, or that the page is off,
ask the user first (it is an apply). Then run
`terraform -chdir=jobvm-install apply -replace='module.jobvm.random_password.setup_token[0]'`
and tell the user to open the new `setup_url`. If the page says that
GitHub made the App on another account, tell the user to delete that App
with the link on the page and start again ([github-apps.md](https://jobvm.dev/docs/github-apps), "The
setup page").

Token mode: tell the user to add a repository webhook in GitHub. The URL
comes from `terraform -chdir=jobvm-install output -raw webhook_url`. Set
the content type to JSON and select the event "Workflow jobs". The user
reads the secret with
`gcloud secrets versions access latest --secret=NAME-webhook-secret --project=PROJECT`
(`NAME` is the install name, default `jobvm`) and pastes it into GitHub,
not into the chat.

### 7. Run the first job

Ask the user to add a job to a workflow in a **private** repository and
run it (by default, the controller refuses public repositories unless
they are listed in `allowed_public_repos`):

```yaml
jobs:
  hello:
    runs-on: jobvm/cpu=2
    steps:
      - run: echo "hello from $(hostname)"
```

Then:

```
jobvm doctor --stage first-job --project PROJECT --region REGION --repo OWNER/REPO --json
```

Doctor stage: `first-job`. `gh.latency` shows queue-to-start times.
With `image_x64` and `image_arm64` empty (the default), the module uses
the public JobVM image families when the release has them, else the
stock Ubuntu images. Expect 124 to 156 s for a new VM with the stock
image (a test install, one run each). With the JobVM image, the p50 was
24 to 27 s ([start-time.md](https://jobvm.dev/docs/start-time)).

Optional, with the user's approval: let the doctor start an existing
workflow that has `on: workflow_dispatch`, and follow it:

```
jobvm doctor --stage first-job --project PROJECT --region REGION --repo OWNER/REPO \
  --run-test OWNER/REPO --workflow smoke.yml --json
```

### 8. Optional: the console

To see the health in a browser, add `enable_console = true` to the module
block, then `terraform -chdir=jobvm-install plan -out tfplan` and (after
approval) `terraform -chdir=jobvm-install apply tfplan`. The URL is
`terraform -chdir=jobvm-install output -raw console_url`. The
user reads the login token with
`gcloud secrets versions access latest --secret=NAME-console-token --project=PROJECT`
(`NAME` is the install name, default `jobvm`).
After this login, the console offers a passkey, so the user does not need
the token each time
([architecture.md](https://jobvm.dev/docs/architecture#sign-in-with-a-passkey)).

## IAM for apply

`pre.gcp.iam` tests the 39 permissions of the default resources.
`roles/owner` on the project has all of them. A FAIL lists each missing
permission with a predefined role that has it, for example
`logging.sinks.create (roles/logging.configWriter)`. The fix names the
missing roles. Tell the user these roles. Do not grant roles yourself.

Without owner, this set has all 39 permissions (read with
`gcloud iam roles describe` on 2026-11-27 and 2026-11-28). Before the
apply, run `jobvm doctor --stage preflight --project PROJECT` with the account of the
user. `pre.gcp.iam` then shows if a permission is missing.

- `roles/browser`
- `roles/resourcemanager.projectIamAdmin`
- `roles/serviceusage.serviceUsageAdmin`
- `roles/iam.serviceAccountAdmin`, `roles/iam.serviceAccountUser`
- `roles/iam.roleAdmin` (the two custom roles of `narrow_compute_iam`,
  default `true`)
- `roles/compute.networkAdmin`, `roles/compute.securityAdmin`,
  `roles/compute.instanceAdmin.v1`
- `roles/run.admin`
- `roles/cloudtasks.queueAdmin`, `roles/cloudscheduler.admin`
- `roles/secretmanager.admin`
- `roles/storage.admin`
- `roles/monitoring.dashboardEditor`
- `roles/artifactregistry.admin`
- `roles/logging.configWriter`
- `roles/bigquery.admin` (it has the permissions of
  `roles/bigquery.dataEditor` and `roles/bigquery.dataOwner`)
- `roles/datastore.owner`, only with `enable_console = true` or
  `console_iap_members`: the apply makes the
  [database of the console](https://jobvm.dev/docs/observability#the-database-of-the-console).
  `pre.gcp.iam` does not test this permission. Without the role, set
  `console_database = "none"`.
- `roles/pubsub.admin` (the egress alert topic, on by default:
  `egress_baseline`)
- `roles/monitoring.editor` in place of
  `roles/monitoring.dashboardEditor` when `alerts`, `alert_emails` or
  `egress_alert_email` is set (the alert policies and the notification
  channels). `--production` sets `alerts = {}`.

## Quotas

Read [../quotas.md](https://jobvm.dev/docs/quotas). A new project (measured on 2026-11-26)
has these limits. They stop jobs before the CPU quotas do:

| Quota | New project | Effect with the defaults |
| --- | --- | --- |
| `IN_USE_ADDRESSES` (region) | 8 | at most 8 runner VMs at the same time (`egress = "external_ip"`) |
| `HDB-TOTAL-GB` (region) | 500 | at most 6 jobs with the 75 GB `hyperdisk-balanced` boot disk of the default `c4d` job |
| `CPUS_ALL_REGIONS` | 32 | 16 jobs with `cpu=2`, 4 jobs with `cpu=8` |
| `CPUS-PER-VM-FAMILY` (region, `vm_family=C4D`) | differs per project | when it is too small for a job, the launcher falls back to t2d, n2d and n2 |
| `GPUS_ALL_REGIONS` | 0 | no `gpu=` job can start |

With the defaults, a new project runs 6 parallel default jobs.
`jobvm init` tells this before the apply (step 1). The two options, and
their trade-offs, are in [../quotas.md](https://jobvm.dev/docs/quotas), "First run in a
new project":

- `--fit-quotas`: smaller settings that work now (`max_vms`, a smaller
  boot disk). The runner VMs keep their external IPs. When the IP
  addresses are the limit, `max_vms` is the address limit (8 in a new
  project), and init prints the IP quota request. Use
  `--fit-quotas=nat` only on the user's request: it changes the egress
  mode, and Cloud NAT has a data cost.
- A quota request. Send it early: the review can take minutes to days.

Rules for an agent:

1. Run `jobvm quota plan --project PROJECT --region REGION --json`. It
   only reads. Add `--max-vms`, `--egress` and `--vm-disk-gb` when the
   install sets them.
2. Tell the user each short quota, the value to ask for, and the
   command. Ask one question at a time.
3. Never send a quota request without the user's consent. A request
   changes the user's project, and Google can contact the user.
4. You may run `jobvm quota request --project PROJECT --dry-run`. It sends
   `validateOnly=true`, and Google changes nothing.
5. Ask the user: "Send these N quota requests to Google now?" Only after
   a clear yes, run `jobvm quota request --send --yes --email EMAIL ...`. Ask the
   user for the e-mail. Do not guess it, and do not write it in a file.
6. Do not change a pending request. `jobvm quota status --project PROJECT` shows the state.
7. Google states no fixed review time. Check `jobvm quota status --project PROJECT` later.
   When Google denies a request, tell the user the options in
   [quotas.md](https://jobvm.dev/docs/quotas) ("When Google denies a request").

## A second install in the same project

When the project already has a JobVM install, read
[Several installs in one project](https://jobvm.dev/docs/architecture#several-installs-in-one-project)
first. Then do these steps:

1. Ask the user for a new install name. `--name` and the
   Terraform module take a lower case letter first, then lower case
   letters, digits and `-`. The name has 19 characters or fewer, and 45
   characters or fewer together with the project ID. It must not be the
   name of the other install, and it must not start with that name and
   `-` (not `jobvm-test` beside `jobvm`; use for example `ci-test`).
2. Ask the user for a new env (Terraform `env`). It must not be the env of
   the other install. The default env is `production`.
3. Use a new folder and run the short path with the two values:
   ```
   jobvm install --yes --json --project PROJECT --region REGION --owner OWNER \
     --dir NAME --name NAME --env ENV --max-vms 2
   ```
   `--max-vms 2` keeps a test install small. Ask the user for the number.
   `--max-vcpus N` limits the vCPUs in the same way.
   Read `settings` in the JSON and tell the user the env, `max_vms`,
   `max_vcpus` and egress before the approval. The command stops when the
   project has an install with this name (exit code 2), or when another
   install of the project has this env, in any region (the check
   `pre.gcp.installs`, exit code 1). For the manual path, `jobvm init
   --yes` has the same flags.
   CAUTION: do not copy the folder, the state or the `backend` block of
   the first install. When `reason` starts with `refused:`, do not run
   `terraform apply` by hand. Tell the user the reason.
   Do not set `billing_export_dataset` to the dataset of the other
   install.
4. After the apply, run
   `jobvm doctor --project PROJECT --region REGION --name NAME --stage deployed --json`.
   The check `gcp.installs` must not be FAIL.
5. Tell the user to add `env=ENV` (the env of step 2) to the `runs-on` labels of the
   workflows that use the new install.

## A second install in another project

Use the same command with the other `--project` and a new `--dir`. The
name can be the same. Ask the user if the GitHub Apps of the two installs
will be on the same repositories:

- Yes: give the new install its own `--env`, and add `env=ENV` to the
  labels of its workflows. With the same env, each install makes a VM for
  each job.
- No: the env can be the same.

The CLI reads one project only, so it does not find this problem.

## Common failures

| Failure | Fix |
| --- | --- |
| `jobvm init`: "the module source ... is not reachable" | The module repository has no tag for this CLI version, or the network blocks `github.com`. Check `jobvm version` (a release, not `dev`). Tell the user the fix line of init; do not change `--module-source` without a request. |
| `Quota 'CPUS_ALL_REGIONS' exceeded` or `Quota 'N2D_CPUS' exceeded` | `gcp.quota` shows the numbers and the commands. Follow "Quotas" above, or set `max_vms` lower. |
| HTTP 500 `PermissionDenied` on the first webhooks | IAM propagation. Wait 5 minutes. Rerun the workflow in token mode. |
| slow runner start with `egress = "nat"` | The start time of `nat` varies by region (our tests). Tell the user the options: `external_ip` (the default), or `self_nat` or `managed_proxy` for fixed egress IPs ([egress.md](https://jobvm.dev/docs/egress)). Do not change `egress` without the user's request. |
| apply fails on the queue name | Cloud Tasks reserves deleted names for up to 3 days. The module adds a suffix; keep it. For the serverless queues (`NAME-sl-HEX`) after `serverless_runners` went off and on again: ask the user, then set `serverless_queue_name_suffix`. |
| job VMs power off at boot; `gcp.boot-failures` WARN with `agent_loader` | The agent loader (`agent_delivery = "gzip"`, the default) failed. Read `loader_error` in the check details. A custom image needs `curl`, `base64`, `gzip` and `sha256sum`. Tell the user ([runner-lifecycle.md](https://jobvm.dev/docs/runner-lifecycle), "The agent loader"). `agent_delivery = "direct"` does not help on Google Cloud: the agent is larger than the 256 KiB metadata limit, so the controller uses gzip. |
| a job stays queued in a public repository; controller logs `webhook: job refused` (HTTP 403) | Public repositories are refused by default (`allowed_public_repos = []`). Test on a private repository, or ask the user before adding `"OWNER/REPO"` to `allowed_public_repos` in `main.tf` (fork PRs and `pull_request_target` stay refused; [security.md](https://jobvm.dev/docs/security)). |
| a job stays queued after its VM ran | A JIT runner took another job with the same labels. Rerun the job. |
| `terraform destroy` | Never run it without an explicit request. Show `terraform plan -destroy` first. |
| `gcp.installs` or `pre.gcp.installs` FAIL: another install has the same env | Two installs take the same jobs. Give the new install another env: `--env ENV`. See "A second install in the same project" above. |
