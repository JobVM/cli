# Install JobVM in a home lab (instructions for AI agents)

> **Preview.** The home-lab provider is built and unit-tested. It has not
> run on a real Incus host yet. It is not in the launch scope. The Incus
> runner image and the systemd unit are not released yet. Tell the user
> this before you start, and get a yes.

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
| GitHub App ID (auth mode app) | `123456` | empty; fill in later |
| Instance type | `virtual-machine` | `virtual-machine` (needs KVM). `container` is weaker isolation: only for trusted repositories. |

## Steps

Run the commands on the Incus host.

### 1. Write the install files

```
jobvm init --yes --provider homelab --owner OWNER --auth app --app-id APPID \
  --dir jobvm-install --no-doctor
```

Output: `jobvm.env` (mode 0600), `docker-compose.yml`, `.gitignore`.
Do not print `jobvm.env` after a secret is in it.

### 2. Preflight

```
jobvm doctor --provider homelab --env-file jobvm-install/jobvm.env --stage preflight --json
```

Doctor stage: `preflight`. It checks the env file, `/dev/kvm`, the Incus
socket and project, and the runner image. Expected FAIL lines on a new
host and their fixes (ask before each command):

| Check | Fix |
| --- | --- |
| `pre.hl.incus` | install Incus 6.0 LTS or later, `incus admin init`, add the user to `incus-admin`, then `incus project create jobvm -c features.images=false -c features.profiles=false` |
| `pre.hl.image` | there is no public Incus runner image yet; tell the user and stop |
| `pre.hl.kvm` | turn on virtualization in the BIOS, or use `--instance-type container` |
| `pre.hl.env` | set the value that the details name |

### 3. GitHub credential

App mode: the user creates the App by hand in the GitHub settings of the
owner, installs it on the repositories, and saves the key as
`/etc/jobvm/github-app.pem` (mode 0600). Do not ask for the key content.

Token mode: tell the user to run, in `jobvm-install` (the token does not
show):

```
(umask 077; printf 'GITHUB_TOKEN=%s\n' "$(gh auth token)" >> jobvm.env)
```

Run step 2 again. `pre.hl.env` must be PASS.

### 4. Start the controller

Ask first. The compose file uses the image name
`jobvm-controller:homelab`. Give that name to the public controller
image of the CLI version (`X.Y.Z` from `jobvm version`), then start the
controller in `jobvm-install`:

```
docker pull ghcr.io/jobvm/controller:vX.Y.Z
docker tag ghcr.io/jobvm/controller:vX.Y.Z jobvm-controller:homelab
sudo install -d -o 65532 -g 65532 -m 0700 /var/lib/jobvm
INCUS_ADMIN_GID=$(getent group incus-admin | cut -d: -f3) docker compose up -d
```

The compose file mounts the host folder `/var/lib/jobvm` at the same
path in the container. The controller keeps its journal and its state
there. The doctor reads the state in this folder. Only root and uid 65532
can read it, so run the `deployed` stage with `sudo`:

```
sudo "$(command -v jobvm)" doctor --provider homelab --env-file jobvm-install/jobvm.env --stage deployed --json
```

Doctor stage: `deployed` (`hl.controller`, `hl.instances`,
`hl.job-usage`, `hl.license`, `hl.vendor-telemetry`).

### 5. GitHub and the first job

```
jobvm doctor --provider homelab --env-file jobvm-install/jobvm.env --stage github --repo OWNER/REPO --json
```

The home lab has no public endpoint. Pull intake (scale sets) is
planned. Today a webhook needs a tunnel to
`/webhook` only and `JOBVM_WEBHOOK_SECRET`. Never expose `/tasks`.

Ask the user to run a workflow with `runs-on: jobvm/cpu=2`, then:

```
jobvm doctor --provider homelab --env-file jobvm-install/jobvm.env --stage first-job --repo OWNER/REPO --json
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
