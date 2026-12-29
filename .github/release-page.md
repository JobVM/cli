The `jobvm` command 1.4.1 for Linux, macOS and Windows. The Terraform module is in [jobvm/terraform-google-jobvm](https://github.com/jobvm/terraform-google-jobvm/releases/tag/v1.4.1).

## What is new

- With `max_vms`, `max_vcpus` or the `max_vms` of a fleet, jobs that come at the same time can start sooner.
- `details.steps_ms` of `launch.done` has the parts of the step `caps`: `caps_list`, `caps_queue`, `caps_gap`, `caps_read`, `caps_write` and `caps_retry`.
- A job whose end event got lost had a wrong end time in the console, for example 14 minutes too late.
- Damaged data of one day in the console database stopped the work for all later hours, so the pages became slow.
- The runner version of a job is now the version that ran the job.
- Optimize and the insights views do not name the runner as a cause when they do not know the version before or after the change.

## Read before you upgrade

- `insights_tables = true` (the default): `terraform apply` adds the column `runner_version_read` to `job_facts_table` and changes the daily query. The table and its rows stay. When the daily query starts during the apply, that run can fail and change nothing. The next run writes the missing days. From this version, a new column in a later version does not stop the daily query.
- Before the apply, your own `infra_failure_classes` in `alerts`, and your own alerts or dashboards with a list of classes: add `runner_crashed`. The default has it.

## Upgrade

```sh
# 1. Get the new command
curl -fsSL https://github.com/jobvm/cli/releases/latest/download/install.sh |
  JOBVM_VERSION=1.4.1 sh
# 2. Read the plan. This changes nothing
jobvm upgrade --dry-run
# 3. Change the version in main.tf
jobvm upgrade
# 4. See the plan, then say yes
jobvm apply
```

Run the commands in the folder that has `jobvm-install`. For a first install, run `jobvm install` after command 1.

## More

- All changes: [jobvm.dev/releases](https://jobvm.dev/releases#v1.4.1), or [the copy on GitHub](https://github.com/jobvm/cli/blob/v1.4.1/cmd/jobvm/changelog.md)
- How to upgrade and how to go back: [Upgrade JobVM](https://jobvm.dev/docs/upgrade)
- Check the signature: [Verify a download](https://github.com/jobvm/cli/blob/v1.4.1/README.md#verify-a-download). `install.sh` checks it too when `cosign` is on your `PATH`.
