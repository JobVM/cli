# Install JobVM in a home lab (instructions for AI agents)

> **Preview.** The home-lab provider is not in the launch scope. The
> Incus runner image and the systemd unit are not released yet. Until
> then, jobs use a stock Ubuntu image: a slow start and no cache. Tell
> the user this before you start, and get a yes.

Read [README.md](README.md) first: the safety rules and the doctor JSON
format apply to every step here.

The result: one controller (a container or a systemd unit) on a Linux
host. Each job gets a fresh Incus virtual machine (or container).

## Inputs to collect

Ask one question at a time.

| Value | Example | Default |
| --- | --- | --- |
| GitHub owner (organization or user) | `acme` | none |
| Auth mode | `app` | `app`. `token` only for a first test. |
| GitHub App ID (auth mode app) | `123456` | empty: the user sets it in step 3 |
| Instance type | `virtual-machine` | `virtual-machine` (needs KVM). `container` is weaker isolation: only for trusted repositories. |

## Steps

Run the commands on the Incus host, all in the same folder: the parent
folder of `jobvm-install`.

### 1. Write the install files

```
jobvm init --yes --provider homelab --owner OWNER --auth app \
  --dir jobvm-install --no-doctor
```

Add `--app-id APPID` when the App exists already. Else the user sets
`GITHUB_APP_ID` in step 3.

Output: `jobvm.env` (mode 0600), `docker-compose.yml`, `.gitignore`.
Do not print `jobvm.env` after a secret is in it.

### 2. Preflight

The checks read the key file of step 3 (owner uid 65532, mode 0400), so
run the doctor with `sudo` in each step:

```
sudo "$(command -v jobvm)" doctor --provider homelab \
  --env-file jobvm-install/jobvm.env --stage preflight --json
```

Doctor stage: `preflight`. It checks the env file, `/dev/kvm`, the Incus
socket and project, and the runner image. Expected FAIL lines on a new
host and their fixes (ask before each command):

| Check | Fix |
| --- | --- |
| `pre.hl.incus` | install Incus 6.0 LTS or later, `incus admin init`, add the user to `incus-admin`, then `incus project create jobvm -c features.images=false -c features.profiles=false` |
| `pre.hl.image` | there is no public Incus runner image yet. Ask the user to set `JOBVM_IMAGE_X64=images:ubuntu/24.04/cloud` in `jobvm.env` (a stock image: slow start, no cache). The check is then SKIP |
| `pre.hl.kvm` | turn on virtualization in the BIOS, or use `--instance-type container` |
| `pre.hl.env` | set the value that the details name |

### 3. GitHub credential

App mode: the user does these steps by hand. Do not ask for the key
content or the webhook secret.

1. Create the App in the GitHub settings of the owner, with these
   permissions: Actions (write), Checks (write), Administration (write,
   for repository runners), Contents (read), Organization self-hosted
   runners (write), Metadata (read).
2. For webhook intake (step 5): set the webhook URL to the tunnel URL
   plus `/webhook`, set a webhook secret, and select the event
   "Workflow job". Without a tunnel, turn the webhook off.
3. Install the App on the repositories.
4. Save the private key as `/etc/jobvm/github-app.pem`, readable by the
   container user (uid 65532):
   `sudo chown 65532 /etc/jobvm/github-app.pem` and
   `sudo chmod 0400 /etc/jobvm/github-app.pem`.
5. In `jobvm-install/jobvm.env`, set `GITHUB_APP_ID` to the App ID. For
   webhook intake, also set `JOBVM_WEBHOOK_SECRET` to the webhook
   secret.

Token mode: tell the user to run this command (the token does not
show):

```
(umask 077; printf 'GITHUB_TOKEN=%s\n' "$(gh auth token)" >> jobvm-install/jobvm.env)
```

Run step 2 again. `pre.hl.env` must be PASS.

### 4. Start the controller

Ask first. The compose file uses the image name
`jobvm-controller:homelab`. Give that name to the public controller
image of the CLI version (`X.Y.Z` from `jobvm version`), then start the
controller:

```
docker pull ghcr.io/jobvm/controller:vX.Y.Z
docker tag ghcr.io/jobvm/controller:vX.Y.Z jobvm-controller:homelab
sudo install -d -o 65532 -g 65532 -m 0700 /var/lib/jobvm
INCUS_ADMIN_GID=$(getent group incus-admin | cut -d: -f3) \
  docker compose -f jobvm-install/docker-compose.yml up -d
```

The compose file mounts the host folder `/var/lib/jobvm` at the same
path in the container. The controller keeps its journal and its state
there. The doctor reads the state in this folder. Only root and uid 65532
can read it. This is one more reason for `sudo`:

```
sudo "$(command -v jobvm)" doctor --provider homelab \
  --env-file jobvm-install/jobvm.env --stage deployed --json
```

Doctor stage: `deployed` (`hl.controller`, `hl.instances`,
`hl.job-usage`, `hl.license`, `hl.vendor-telemetry`).

### 5. GitHub and the first job

```
sudo "$(command -v jobvm)" doctor --provider homelab \
  --env-file jobvm-install/jobvm.env --stage github --repo OWNER/REPO --json
```

A webhook needs a tunnel to `/webhook` only, and
`JOBVM_WEBHOOK_SECRET` (step 3). Never expose `/tasks`. Pull intake
(scale sets) is planned. After a change of `jobvm.env`, restart the
controller:
`docker compose -f jobvm-install/docker-compose.yml up -d --force-recreate`.

Ask the user to run a workflow with `runs-on: jobvm/cpu=2`, then:

```
sudo "$(command -v jobvm)" doctor --provider homelab \
  --env-file jobvm-install/jobvm.env --stage first-job --repo OWNER/REPO --json
```

## Common failures

| Failure | Fix |
| --- | --- |
| the controller cannot open the Incus socket in Docker | rootless Docker cannot use the host group; use rootful Docker or systemd |
| the key file is not readable in the container | the image runs as uid 65532; make the key readable for it, mode 0400 |
| the controller cannot write `/var/lib/jobvm/tasks.jsonl` | Docker made the host folder as root; run `sudo chown 65532:65532 /var/lib/jobvm` and `sudo chmod 0700 /var/lib/jobvm` |
| `hl.job-usage` or `hl.license` cannot read the state | run the doctor with `sudo`; only root and uid 65532 can read `/var/lib/jobvm` |
| jobs wait in the queue | `JOBVM_MAX_INSTANCES`, `JOBVM_MAX_CPU`, `JOBVM_MAX_MEMORY_GB` are reached; the task retries for 30 minutes |
| a job stays queued after its machine ran | a JIT runner took another job with the same labels; rerun the job |
