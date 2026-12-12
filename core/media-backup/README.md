# core/media-backup — the daily copy of the clients' media

Cloudflare R2 keeps no old versions, so a file deleted from a client's media
bucket is gone. Once a day the CronJob `media-copy` makes a Scaleway bucket
equal to each client's R2 bucket. The Scaleway bucket is versioned: what the
copy deletes stays there as an old version for 90 days. The decisions are in
the [Plan](../../docs/plans/client-media-backup-each-client-bucket-has-an-off-account-copy.md);
adding a client, restoring a file and reading a failure are in the
[Procedure](../../docs/runbook/back-up-a-client-media-bucket.md).

| File | What it is |
|---|---|
| `copy/buckets` | The list: R2 bucket, Scaleway bucket, deletes allowed in one run. The next client is one more line |
| `copy/copy.sh` | The run. Its header says what it does and when it fails |
| `copy/copy.test.mjs` | Its tests, on the CronJob's own rclone image with folders as buckets: `node --test core/media-backup/copy/*.test.mjs` (docker) |
| `cronjob.yaml` | 02:30 UTC each day, no retry pod |
| `r2-client-media-readonly.enc.yaml` | R2 token `client-media-copy-ro`: Object Read on the listed R2 buckets |
| `scw-client-media.enc.yaml` | Key of the IAM application `client-media-copy` on the Scaleway Project `client-media` |
| `namespace.yaml` | `media-backup`, applied by `kluster services seed` |

Two guards keep a fault on the R2 side from emptying a copy. An R2 bucket that
lists no object while its copy holds some fails the run before any delete, and
`--max-delete` stops a run at the list's limit. A third stands behind them:
the bucket policy refuses the key the delete of an old version
([ADR 0012](../../docs/adr/0012-mail-is-self-hosted-on-stalwart-and-sent-through-amazon-ses.md),
Amendment 2026-12-12).

A failed run raises `KubeJobFailed` after 15 minutes. `ClientMediaCopyLate`
(`core/monitoring/rules/media-backup.yaml`) fires when no run has succeeded
for 30 hours, also when the job never started. Not in a rehearsal: the job
would read the clients' live buckets and write their one copy.
