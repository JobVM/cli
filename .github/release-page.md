The `jobvm` command 1.4.0 for Linux, macOS and Windows. The Terraform module is in [jobvm/terraform-google-jobvm](https://github.com/jobvm/terraform-google-jobvm/releases/tag/v1.4.0).

## What is new

- Jobs that wait in a zone of Google Cloud with an outage can now start: after 10 minutes, JobVM makes a new VM in another zone, if the job can use one.
- Overview tells you what to do now: first what stops jobs, then what costs money or time, then advice.
- Trends finds the workflows that became slower or faster, and shows what changed at the same time.
- You get answers sooner: the page of a job, `jobvm logs`, `jobvm cost`, `jobvm rightsize` and `jobvm doctor` are faster.
- You can list the jobs of one day: Jobs has two dates in its filter, and the charts of Overview, Trends and Cost link to the jobs of a day.
- The CLI protects the console token: it sends a token from Secret Manager only to the install that the token is for.

## Read before you upgrade

- Before the apply, NAT VMs or proxy VMs of JobVM (`self_nat` or `managed_proxy`): apply when few jobs run, because the plan can replace these VMs. This occurs when their eBPF metrics are on, which is the default. JobVM replaces them one after the other, and long connections of running jobs through a replaced VM break.
- Before the upgrade, scripts: give `--dir DIR` to `jobvm upgrade`, and `--max N` to `jobvm events`. Without `--dir`, `jobvm upgrade` changes nothing in a script, and its exit code is now 3, not 0. Without `--max`, `jobvm events` now stops on a busy install after about 15 seconds with the newest events.
- Before the upgrade, your own alerts and queries on the event `launch.fail`: they can count fewer events.
- Before the upgrade, scripts with `JOBVM_CONSOLE_TOKEN` or `JOBVM_CONSOLE_URL`: set both or none, else `jobvm` can stop with exit code 2.
- After the apply, an outage of one zone: a job that waits there can get a second VM in another zone, so the number of VMs can go over `max_vms` and `max_vcpus`.

## Upgrade

```sh
# 1. Get the new command
curl -fsSL https://github.com/jobvm/cli/releases/latest/download/install.sh |
  JOBVM_VERSION=1.4.0 sh
# 2. Read the plan. This changes nothing
jobvm upgrade --dry-run
# 3. Change the version in main.tf
jobvm upgrade
# 4. See the plan, then say yes
jobvm apply
```

Run the commands in the folder that has `jobvm-install`. For a first install, run `jobvm install` after command 1.

## More

- All changes: [jobvm.dev/releases](https://jobvm.dev/releases#v1.4.0), or [the copy on GitHub](https://github.com/jobvm/cli/blob/v1.4.0/cmd/jobvm/changelog.md)
- How to upgrade and how to go back: [Upgrade JobVM](https://jobvm.dev/docs/upgrade)
- Check the signature: [Verify a download](https://github.com/jobvm/cli/blob/v1.4.0/README.md#verify-a-download). `install.sh` checks it too when `cosign` is on your `PATH`.
