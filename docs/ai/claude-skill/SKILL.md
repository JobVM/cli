---
name: install-jobvm
description: Use when the user asks to install, set up, bootstrap or check JobVM (ephemeral GitHub Actions runners, one VM per job, in their own Google Cloud project or home lab). Guides the short path (jobvm install) or the manual path (jobvm init and terraform), and runs the jobvm doctor stage after each step.
---

# Install JobVM

JobVM runs each GitHub Actions job on a fresh VM in the user's own cloud
project or home lab. This skill installs it and checks each step with
`jobvm doctor`. There are two paths:

- The short path: `jobvm install`. It is for Google Cloud with a GitHub
  App. One command turns on the APIs, runs the preflight, writes
  `main.tf`, plans, applies after an approval, and waits for the
  `deployed` stage.
- The manual path: `jobvm init`, then `terraform` and one doctor stage
  after each step. Use it for the home lab, for token mode, and when the
  user wants to run each command.

OpenTofu works the same: with OpenTofu 1.9 or later, use `tofu` in
place of `terraform` in the commands of this page.

## Before you start

1. Read `docs/ai/README.md` of the `jobvm/cli` repository
   (<https://github.com/jobvm/cli/tree/main/docs/ai>). Its safety rules
   have priority over speed.
2. Ask which provider: `gcp` (Google Cloud) or `homelab` (Incus, preview). AWS is
   planned: say so and stop for AWS.
3. Read `docs/ai/gcp.md` or `docs/ai/homelab.md` and follow its steps in
   order.

## Hard rules

- Never ask for a token, key, webhook secret or setup URL in the chat.
  Never print one. Use the pipe commands from the provider file.
- Ask before `terraform apply`, `terraform destroy`, `docker push`,
  `docker compose up`, and any `gcloud` or `incus` command that creates
  or deletes. Show `terraform plan` output first.
- Ask before `jobvm quota request` and `gcloud quotas preferences
  create|update`. A quota request changes the user's project.
  `jobvm quota plan` and `jobvm quota request --dry-run` only read.
- Use `jobvm install --yes --json` (short path) or `jobvm init --yes` (manual
  path), and `jobvm doctor --json`. `--yes` of `jobvm install` does not
  approve the apply: the command stops with exit code 3 before the
  apply. Give `--approve-apply` only after the user said yes to the plan
  that the command showed. Exit code 1 is a FAIL or a step to do. The
  JSON has `status`, `step`, `next_step` and `next_command`. At the stop
  before the apply, it has `plan` and `approve_command`, and no
  `next_command`. Run `approve_command` only after the user approved the
  plan.
- After each step, run the doctor stage that the step names. Continue only
  when the JSON has `"ok": true`. Follow `next_step`.
- Report each FAIL with its `reason` and `fix`. Do not change IAM or
  organization policies for the user.
- Do not run `jobvm doctor --run-test` without approval: it starts a
  workflow run.

## Stage order

| Step | Doctor stage |
| --- | --- |
| `jobvm install` (short path) | runs `preflight` and `deployed` itself; then `--stage github` |
| `jobvm init` | `--stage preflight` |
| `terraform apply` or controller start | `--stage deployed` |
| GitHub App created and installed | `--stage github --repo OWNER/REPO` |
| first workflow run with `runs-on: jobvm/cpu=2` in a private repository (public repositories are refused by default) | `--stage first-job --repo OWNER/REPO` |
