---
title: "Client media backup: each client bucket has an off-account copy"
description: "Why a client's R2 media bucket needs a copy outside Cloudflare, why a daily copy into a versioned Scaleway bucket was chosen, and the steps that build and prove it."
type: plan
status: proposed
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

The work waits because the bucket is still empty: the shop writes to it only
once its Secret exists, in the alarmi-mk Plan's go-live part. The copy has to
run before the owner's first real upload. The job is built for any client
bucket, so the next client's bucket is one more entry, not another job.

## Steps

**Done when:** a daily job copies `alarmimk-media` into a versioned Scaleway
bucket; a test object deleted from `alarmimk-media` on live is restored from its
old version in the copy; a failed or late copy raises an alert; and a
Procedure page adds the next client bucket to the job.

- [ ] Decide in a grill: the copy tool and where it runs, the time old
      versions are kept (the mail bucket keeps 30 days), one Scaleway Project
      per client bucket or one for all client media, whether staging buckets
      are copied too, and how a failed or late copy is reported (an alert on
      the Job, or a freshness check from outside like the restore drill's
      watcher).
- [ ] The operator creates the Scaleway Project, the versioned bucket with its
      expiry rule for old versions, a key that can read, write and delete
      objects in that bucket only, and an R2 token with Object Read on
      `alarmimk-media` only; each value goes to Bitwarden and its entry to the
      Secret Catalog.
- [ ] The copy job in `core/`, sized by ADR 0013 and proven in the rehearsal
      project before live.
- [ ] Live: the first copy, then the restore proof with a deleted test object.
- [ ] The alert on a failed or late copy.
- [ ] A Procedure page: add a client bucket to the copy.
