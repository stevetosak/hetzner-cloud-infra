---
title: "Client media backup: each client bucket has an off-account copy"
description: "Why a client's R2 media bucket needs a copy outside Cloudflare, why a daily copy into a versioned Scaleway bucket was chosen, and the steps that build and prove it."
type: plan
status: done
topics: [backups, storage]
---

The product images and documents of the shop alarmi.mk live in the R2 bucket
`alarmimk-media`, served at `media.alarmi.mk`. The shop owner may not keep the
originals, so the bucket can be the only copy of a file. When the owner removes
a file, the shop deletes its objects and keeps only the row in its
`audit_log`, not the file.

R2 itself offers no way back. Its S3 compatibility page lists
`PutBucketVersioning` as unsupported, so a deleted object has no old version.
A bucket lock would keep deleted files, but it refuses every delete of a
locked object with `409 ObjectLockedByBucketPolicy`, which would break the
shop's own removal of a file (both from Cloudflare's R2 pages, read
2026-12-11). R2's durability protects against lost hardware, not against a
delete by mistake, a fault in the shop, a stolen token or the loss of the
Cloudflare account.

On 2026-12-11 the operator chose a daily copy into a versioned bucket at
Scaleway, the pattern the mail blobs already use
([ADR 0012](../adr/0012-mail-is-self-hosted-on-stalwart-and-sent-through-amazon-ses.md)):
a file deleted from R2 is deleted from the copy as well, but its old version
stays there until an expiry rule removes it. The two other options were no
backup, and a second R2 bucket on the same account, which shares the account's
free tier and is lost with the account. The copy sits with another provider,
so neither a Cloudflare account fault nor the shop's R2 token can reach it.

The cost is small. Scaleway's public catalogue (read through its
product-catalog API on 2026-12-11) lists Standard Multi-AZ storage in `nl-ams`
at €0.000022 per GB; read as per hour, that is about €0.016 per GB-month, so
the shop's estimate of 5 GB costs about €0.08 a month, plus €0.01 per GB of
egress on a restore. Both figures are assumed until an invoice confirms them.

The copy has to run before the owner's first real upload. The job is built
for any client bucket, so the next client's bucket is one more entry, not
another job.

## The decisions

The operator decided the open points on 2026-12-12.

- **The tool and its place:** one rclone CronJob in the cluster, with a list
  of client buckets and a key that can only read R2. A schedule in GitHub
  Actions was rejected: its logs are public, and the keys would need a second
  home.
- **Old versions are kept for 90 days.** Thirty days, as for the mail, only
  just cover the 30 days a client's database can be restored to, and a file
  has to outlive the row that names it.
- **One Scaleway Project for all client media,** with a bucket policy that
  refuses the copy's key the delete of old versions
  ([ADR 0012](../adr/0012-mail-is-self-hosted-on-stalwart-and-sent-through-amazon-ses.md#amendments),
  2026-12-12). Each next client then needs fewer steps by hand.
- **Staging buckets are not copied;** they hold development and CI files only.
- **A failed or late copy is a Prometheus alert:** the chart's `KubeJobFailed`
  for a failed run, and a rule of its own when no run has succeeded for 30
  hours. A check from outside, like the restore drill's, would need a marker
  object and a Scaleway key in GitHub, and a dead cluster already reports
  itself.
- **No rehearsal cluster.** The source key cannot write and the target is a
  new, empty bucket, so the proof runs on live with a test object.

## Steps

**Done when:** a daily job copies `alarmimk-media` into a versioned Scaleway
bucket; a test object deleted from `alarmimk-media` on live is restored from its
old version in the copy; a failed or late copy raises an alert; and a
Procedure page adds the next client bucket to the job.

- [x] Decide the copy tool and where it runs, the time old versions are kept,
      one Scaleway Project or one for each client, whether staging buckets are
      copied, and how a failed or late copy is reported. Decided 2026-12-12,
      above.
- [x] The operator creates the Scaleway Project `client-media`, the versioned
      bucket `tosak-alarmimk-media` with its 90-day expiry of old versions and
      its bucket policy, a key for it, and an R2 token with Object Read on
      `alarmimk-media` only; each value goes to Bitwarden and its entry to the
      Secret Catalog. Read back with the copy's key on 2026-12-12: versioning
      enabled, old versions expire after 90 days, and no other bucket listed;
      the R2 token is refused on the staging bucket.
- [x] The copy job in `core/media-backup`, with its tests (PR #202, `11cc861`).
- [x] Live: the first copy, then the restore proof with a deleted test object,
      and the proof that the copy's key cannot delete an old version. On
      2026-12-12 the Job `media-copy-manual-202612121655` left 2 objects and
      119,497 bytes in both buckets; a test image came back from its old
      version with the same sha256, `Content-Type` and `Cache-Control`; the
      delete of an old version was answered with `AccessDenied`.
- [x] The alert on a failed or late copy, seen once in Alertmanager:
      `ClientMediaCopyLate` fired on 2026-12-12 at 17:45:28 UTC, after the
      CronJob's last success time was set back 31 hours, and cleared within a
      minute of the next successful run.
- [x] A Procedure page:
      [Back up a client media bucket](../runbook/back-up-a-client-media-bucket.md).
