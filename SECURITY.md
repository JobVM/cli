# Security policy

This file tells you how to report a security problem in JobVM, and what
we do with your report.

## Report a problem

Send an e-mail to **security@jobvm.dev**.

Do not open a public issue or a pull request for a security problem.

Put these facts in the e-mail, if you have them:

- The part of JobVM and its version (for example `jobvm version`, or the
  image digest).
- The steps that show the problem.
- What an attacker can do with it.
- Your name for the credit, or "no credit".

You can write in English or in Polish.

## Scope

In scope:

- The `jobvm` CLI (`github.com/jobvm/cli`).
- The Terraform module (`github.com/jobvm/terraform-google-jobvm`).
- The controller image (`ghcr.io/jobvm/controller` and its copies on
  `docker.io` and `quay.io`).
- The release files: the cache and collector bundles, the CLI archives,
  `SHA256SUMS` and the signatures.
- The runner VM images that JobVM publishes.
- The license server (`license.jobvm.dev`).
- The website (`jobvm.dev`).

Out of scope:

- Problems in GitHub, Google Cloud, the GitHub Actions runner or other
  third-party software. Report them to their owner. Tell us too, if
  JobVM makes the problem worse.
- A setting that you changed from the JobVM default to a less safe value,
  when the docs tell you the risk.
- Denial of service by volume (floods), spam, social engineering and
  physical attacks.
- Reports from automatic scanners with no proof that the problem is
  real.

## What we do, and when

Business days are Monday to Friday.

| Step | Time |
| --- | --- |
| We acknowledge your report | in 2 business days |
| We give you a first assessment (severity, in scope or not) | in 10 business days |
| We release a fix for a **critical** problem | in 7 days after we confirm it |
| We release a fix for a **high** problem | in 30 days after we confirm it |
| We release a fix for a **medium** or a **low** problem | in the next planned release after we confirm it |

We use the CVSS base score for the severity. We raise the severity when
the default JobVM setup can be attacked.

When we cannot meet a time, we tell you why and give a new date.

We publish a security advisory for each fixed problem that affects a
release. We name you in the advisory, if you agree.

## Supported versions

We fix security problems in the newest release only. We do not
fix older releases. Upgrade with `jobvm upgrade`.

## Rules for research

- Test only on your own JobVM install and your own cloud project.
- Do not read, change or delete data that is not yours. If you see data
  of other people by accident, stop, and tell us in your report.
- Do not make a service slow or stop it.
- Give us the time of the table above before you tell other people.
  We agree on a publication date with you. If we do not agree, the date
  is 90 days after your report.

## Safe harbor

If you follow the rules above in good faith, we do not take legal action
against you, and we do not ask other people to do so. We consider your
research authorized. If a third party takes legal action against you for
research that follows these rules, we tell them that your research was
authorized.

## No bounty

We do not pay money for reports. We give credit in the advisory.

## Machine-readable contact

The website has the same contact in `https://jobvm.dev/.well-known/security.txt`
(RFC 9116).
