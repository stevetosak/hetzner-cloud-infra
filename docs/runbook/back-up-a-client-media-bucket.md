---
title: "Back up a client media bucket"
description: "How a client's R2 media bucket joins the daily copy into a versioned Scaleway bucket, how a deleted file comes back from the copy, and what to do when the copy fails or is late."
type: procedure
verified: 2026-12-12
topics: [backups, storage]
---

Run this when a client's live media bucket exists
([Add a client media bucket](./add-a-client-media-bucket.md)) and before its
owner uploads the first real file: R2 keeps no old versions, so until the
first copy a deleted file is gone. Staging buckets are not copied. One job
copies every client, [`core/media-backup`](../../core/media-backup/README.md),
so a new client needs a bucket, a wider token and one line, and no new key.
The operator does the steps at Scaleway and Cloudflare by hand. The steps use
`<client>`; `alarmimk` was the first run.

## Add a bucket to the copy

1. In the Scaleway Project `client-media`, create the bucket
   `tosak-<client>-media`: region `nl-ams`, class Standard Multi-AZ, private,
   encryption SSE-ONE, versioning on, object lock off. Bucket names are
   unique over all of Scaleway, so another name may be needed; the list in
   step 4 names it.

2. Give the bucket one lifecycle rule for all objects: expire non-current
   versions after 90 days with the number of versions to retain left empty,
   and abort incomplete multipart uploads after 7 days. 🔴 Leave "Expire
   current versions" off. It would delete the files of the copy itself.

3. Set the bucket policy: Object Storage, tab "Bucket policies", "Create
   bucket policy", with the JSON editor as the method and "Maintain access to
   bucket" checked, so the operator keeps access in the console. The
   application's ID is on the IAM page of `client-media-copy`. Scaleway
   refuses every action that is not listed, and `s3:DeleteObjectVersion` is
   left out on purpose: the key's IAM policy would allow it
   ([ADR 0012](../adr/0012-mail-is-self-hosted-on-stalwart-and-sent-through-amazon-ses.md#amendments),
   2026-12-12).

   ```json
   {
     "Version": "2023-04-17",
     "Id": "client-media-copy",
     "Statement": [
       {
         "Sid": "CopyWithoutDeleteOfOldVersions",
         "Effect": "Allow",
         "Principal": { "SCW": "application_id:<APPLICATION_ID>" },
         "Action": [
           "s3:ListBucket", "s3:ListBucketVersions", "s3:ListBucketMultipartUploads",
           "s3:GetBucketLocation", "s3:GetBucketVersioning", "s3:GetLifecycleConfiguration",
           "s3:GetObject", "s3:GetObjectVersion", "s3:PutObject", "s3:DeleteObject",
           "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"
         ],
         "Resource": ["tosak-<client>-media", "tosak-<client>-media/*"]
       }
     ]
   }
   ```

4. In Cloudflare, add the bucket `<client>-media` to the token
   `client-media-copy-ro` (Object Read only). The token's value should stay
   the same, so no Secret changes (assumed: the platform's DNS token works
   this way, and this token was not widened yet).

5. Add one line to
   [`core/media-backup/copy/buckets`](../../core/media-backup/copy/buckets)
   and merge it. The last number is the most objects one run may delete from
   the copy.

   ```
   <client>-media tosak-<client>-media 200
   ```

6. Start the first copy by hand and read its log:

   ```sh
   J=media-copy-manual-$(date -u +%Y%m%d%H%M)
   kubectl create job --from=cronjob/media-copy -n media-backup $J
   kubectl wait -n media-backup --for=condition=complete --timeout=2h job/$J
   kubectl logs -n media-backup job/$J
   ```

The key itself was made once, for the first client: the IAM application
`client-media-copy` with one policy on the Project `client-media`
(`ObjectStorageObjectsRead`, `ObjectStorageObjectsWrite`,
`ObjectStorageObjectsDelete`, `ObjectStorageBucketsRead`), in the Bitwarden
items that [`secrets.yaml`](../../secrets.yaml) names under `media-backup/`.
A new API key, as for a rotation, has the application as its bearer, not a
person, and `client-media` as its Project for Object Storage: the bucket
policy limits the application alone.

## How to know it worked

The log gives one line of counts for each bucket, and both sides must agree:

```
<client>-media: 42 copied, 0 deleted from the copy
<client>-media: 42 objects, 9120344 bytes; tosak-<client>-media: 42 objects, 9120344 bytes
```

An upload or a removal during the run makes them differ by that object until
the next day.

The bucket's settings are read with the copy's own key:

```sh
export RBW_PROFILE=kluster
K="$(rbw get --field access_key_id kluster/scw-client-media | tr -d '\n')"
S="$(rbw get --field secret_access_key kluster/scw-client-media | tr -d '\n')"
scw() { env -i HOME=$HOME PATH=$PATH AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null \
  AWS_DEFAULT_REGION=nl-ams AWS_REQUEST_CHECKSUM_CALCULATION=when_required \
  AWS_ACCESS_KEY_ID="$K" AWS_SECRET_ACCESS_KEY="$S" \
  aws s3api --endpoint-url https://s3.nl-ams.scw.cloud "$@"; }
B=tosak-<client>-media
scw get-bucket-versioning --bucket $B                # Status: Enabled
scw get-bucket-lifecycle-configuration --bucket $B   # NoncurrentDays: 90, no Expiration
```

The bucket policy is proven by what it refuses, on an object made for the
test. 🔴 Never try this on a client's file: if the policy were wrong, the
delete would work.

```sh
scw put-object --bucket $B --key _infra-check/policy.txt --body /etc/hostname
scw delete-object --bucket $B --key _infra-check/policy.txt   # works: a delete marker
V=$(scw list-object-versions --bucket $B --prefix _infra-check/policy.txt --query 'Versions[0].VersionId' --output text)
scw delete-object --bucket $B --key _infra-check/policy.txt --version-id "$V"   # must answer AccessDenied
```

The old version of the test object expires with the rule after 90 days. On
2026-12-12 the key was refused the delete of the old version and of the
delete marker, both with `AccessDenied`.

## Restore a deleted file

A file comes back as long as its old version exists: 90 days after the run
that deleted it from the copy. A file that was uploaded and deleted between
two runs was never copied.

rclone can read the copy as it was at a past time, so a whole folder comes
back with one command. Choose a time after the run that copied the file and
before the run that deleted it; the runs start at 02:30 UTC, and the versions
show the exact times:

```sh
scw list-object-versions --bucket $B --prefix <folder>/ \
  --query '{versions: Versions[].[Key,VersionId,LastModified], deleted: DeleteMarkers[].[Key,LastModified]}'
```

The restore writes to the client's live bucket with the application's own R2
token, `kluster/<client>-r2-media`; the copy's token can only read. The
values go to the container through the environment, so they are in no command
line:

```sh
restore() ( # <time, RFC 3339> <folder or key>
  f() { rbw get --field "$1" "$2" | tr -d '\n'; }
  export RCLONE_CONFIG_SCW_ACCESS_KEY_ID="$(f access_key_id kluster/scw-client-media)"
  export RCLONE_CONFIG_SCW_SECRET_ACCESS_KEY="$(f secret_access_key kluster/scw-client-media)"
  export RCLONE_CONFIG_R2_ACCESS_KEY_ID="$(f access_key_id kluster/<client>-r2-media)"
  export RCLONE_CONFIG_R2_SECRET_ACCESS_KEY="$(f secret_access_key kluster/<client>-r2-media)"
  docker run --rm \
    -e RCLONE_CONFIG_SCW_TYPE=s3 -e RCLONE_CONFIG_SCW_PROVIDER=Scaleway -e RCLONE_CONFIG_SCW_REGION=nl-ams \
    -e RCLONE_CONFIG_SCW_ENDPOINT=https://s3.nl-ams.scw.cloud -e RCLONE_CONFIG_SCW_VERSION_AT="$1" \
    -e RCLONE_CONFIG_SCW_ACCESS_KEY_ID -e RCLONE_CONFIG_SCW_SECRET_ACCESS_KEY \
    -e RCLONE_CONFIG_R2_TYPE=s3 -e RCLONE_CONFIG_R2_PROVIDER=Cloudflare -e RCLONE_CONFIG_R2_REGION=auto \
    -e RCLONE_CONFIG_R2_ENDPOINT=https://<account>.r2.cloudflarestorage.com -e RCLONE_CONFIG_R2_NO_CHECK_BUCKET=true \
    -e RCLONE_CONFIG_R2_ACCESS_KEY_ID -e RCLONE_CONFIG_R2_SECRET_ACCESS_KEY \
    rclone/rclone:1.71.2 copy "scw:tosak-<client>-media" "r2:<client>-media" \
    --include "/$2" --checksum --metadata -v "${@:3}"
)
restore 2026-12-11T12:00:00Z '<folder>/**' --dry-run   # read the list first
restore 2026-12-11T12:00:00Z '<folder>/**'
```

`copy` adds and never deletes, so files added since that time stay. Each
object comes back under its own key with its `Content-Type` and
`Cache-Control`, which the application needs for its public addresses. The
next daily run copies it again as a current object. On 2026-12-12 a test image
that a run had deleted from the copy came back to `alarmimk-media` this way
with the same sha256, `Content-Type` and `Cache-Control`.

The application must still know the file. When it deleted the database row
with the file, the row has to come back as well, from the PostgreSQL backup
([PostgreSQL recovery runbook](./pg-recovery.md)) or by hand from the
application's own log.

## When the copy fails or is late

`KubeJobFailed` in the namespace `media-backup` reports a failed run after 15
minutes. `ClientMediaCopyLate` fires when no run has succeeded for 30 hours,
whatever the reason. The log of the last Job names the bucket and the error,
without object keys:

```sh
kubectl get jobs -n media-backup
kubectl logs -n media-backup job/<name>
```

- **The R2 bucket lists no object and its copy holds some.** Nothing was
  deleted. Look at the R2 bucket first. If the client really emptied it, take
  its line out of the list, or delete the copy's objects by hand.
- **Exit code 7 with `--max-delete threshold reached`.** The run deleted as
  many objects as the line allows and stopped; their old versions are there.
  When the removal was meant, raise the number in the list until a run has
  passed. When it was not, restore the R2 bucket first: each further run
  deletes up to the limit again.
- **The buckets cannot be listed.** A token or a key was changed or revoked,
  or the bucket policy no longer names the application.

After the repair, start a run by hand as in step 6. A success clears
`ClientMediaCopyLate`; `KubeJobFailed` clears when the failed Job is deleted.
