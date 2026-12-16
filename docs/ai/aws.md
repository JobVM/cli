# Install JobVM on AWS (planned)

Status: planned. There is no AWS provider, no Terraform module and no
doctor for AWS yet. `jobvm init --provider aws` stops with an error.

Instructions for AI agents: do not try to install JobVM on AWS. Tell the
user that AWS is planned, and offer the Google Cloud path
([gcp.md](gcp.md)) or the home-lab path ([homelab.md](homelab.md)).

The planned design for AWS:
EC2 for compute, SQS for the task queue, a Lambda URL or API Gateway for
webhooks, Secrets Manager, S3 for the cache, CloudWatch through OTLP, and
EventBridge for the janitor. When the provider exists, this file gets the
same structure as [gcp.md](gcp.md): inputs, steps, a doctor stage after each step,
and common failures.
