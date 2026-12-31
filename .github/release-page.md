The `jobvm` command 1.4.2 for Linux, macOS and Windows. The Terraform module is in [jobvm/terraform-google-jobvm](https://github.com/jobvm/terraform-google-jobvm/releases/tag/v1.4.2).

## What is new

- The text output of `jobvm doctor` hides values that look like a secret, as the JSON output does.
- `jobvm mcp`: a message with no `id` and no `"jsonrpc": "2.0"` gets an error answer.
- `jobvm install --json`: the `summary` of a plan with no summary is `{}` and not `null`.
- The controller does not hold its locks during more of its network requests, so a slow answer of a cloud service delays fewer other requests.
- Log scrubbing finds more forms of AWS keys, authorization headers and lists of secrets, and the text of a pull request goes through it too.
- The checks of a token (JWT) and of a signed cache upload refuse more malformed values.

## Read before you upgrade

- Home lab: a negative `JOBVM_MAX_INSTANCES`, `JOBVM_MAX_CPU` or `JOBVM_MAX_MEMORY_GB` now stops the controller at the start. Before, it meant no limit. Use 0 for no limit.
- A catalog limit `max_ram_gb` now also applies to a runner of the repository configuration that has no `ram=`. Such a runner that is above the limit is now refused.
- `proxy_allowed_domains` accepts only lower-case domain names with no `*`. `terraform plan` shows an error for another value. Such a value had no effect before.
- `insights_findings = true` now also works when the console has only `console_iap_members`. Then `terraform apply` adds the BigQuery roles that it needs.

## Upgrade

```sh
# 1. Get the new command
curl -fsSL https://github.com/jobvm/cli/releases/latest/download/install.sh |
  JOBVM_VERSION=1.4.2 sh
# 2. Read the plan. This changes nothing
jobvm upgrade --dry-run
# 3. Change the version in main.tf
jobvm upgrade
# 4. See the plan, then say yes
jobvm apply
```

Run the commands in the folder that has `jobvm-install`. For a first install, run `jobvm install` after command 1.

## More

- All changes: [jobvm.dev/releases](https://jobvm.dev/releases#v1.4.2), or [the copy on GitHub](https://github.com/jobvm/cli/blob/v1.4.2/cmd/jobvm/changelog.md)
- How to upgrade and how to go back: [Upgrade JobVM](https://jobvm.dev/docs/upgrade)
- Check the signature: [Verify a download](https://github.com/jobvm/cli/blob/v1.4.2/README.md#verify-a-download). `install.sh` checks it too when `cosign` is on your `PATH`.
