---
title: "Add a client media bucket"
description: "How a client application gets an R2 bucket for its public files: the bucket, its custom domain in the client's zone, a token that reaches that bucket alone, and the checks that prove the listing, the cache and the token's scope."
type: procedure
verified: 2026-12-11
topics: [storage]
---

Run this when a client application stores public files, such as product
images and documents, and serves them under its own domain. The client's
zone must be on the operator's Cloudflare account: R2 serves a custom domain
only from a zone in the bucket's own account. The operator makes the bucket,
the domain and the token by hand in the dashboard, as with every R2 bucket of
the platform ([ADR 0003](../adr/0003-recoverability.md)); the agent proves the
result. The steps use `client.example`; `alarmi.mk` was the first run, on
2026-12-11.

The application uploads through its own server with the S3 API, so the bucket
needs no CORS rule. It writes each object under a key it never reuses, with
its `Content-Type` and `Cache-Control: public, max-age=31536000, immutable`.

## Steps

1. Create the bucket `<client>-media` with location Eastern Europe (`EEUR`),
   storage class Standard and no jurisdiction, the settings of the platform's
   other buckets. A staging bucket for local development and CI is
   `<client>-staging-media` with the same settings. R2's free tier applies to
   Standard storage only, and the whole account shares it.

2. In the bucket's settings, connect the custom domain `media.client.example`
   (staging: `media-staging.client.example`) and set its minimum TLS version
   to 1.2. Keep the Public Development URL (`r2.dev`) disabled: it is
   rate-limited, uncached, and a second way in. 🔴 Keep the name one level
   under the zone. The free Universal SSL certificate covers the apex and
   `*.client.example` only, so `media.staging.client.example` would have no
   certificate.

3. Create an Account API token `<client>-media-rw` with the permission
   Object Read & Write, scoped to that one bucket. The operator stores its
   two values in Bitwarden (profile `kluster`) as `kluster/<client>-r2-media`
   (staging: `kluster/<client>-staging-r2-media`), fields `access_key_id` and
   `secret_access_key`. The application's Secret carries them with the S3
   endpoint `https://<account>.r2.cloudflarestorage.com` and the bucket name,
   under the application's own variable names.

## How to know it worked

The read-only account token `kluster/r2-config-ro` shows the bucket's
settings and its domains, and the storage the account now holds against the
10 GB-month free tier:

```sh
export RBW_PROFILE=kluster A=<account>
H() { printf 'Authorization: Bearer %s\n' "$(rbw get --field api_token kluster/r2-config-ro | tr -d '\n')"; }
API=https://api.cloudflare.com/client/v4/accounts/$A/r2/buckets
curl -sS -H @<(H) $API/<client>-media                  # location EEUR, storage_class Standard
curl -sS -H @<(H) $API/<client>-media/domains/custom   # ssl and ownership active, minTLS 1.2
curl -sS -H @<(H) $API/<client>-media/domains/managed  # enabled false (r2.dev)
curl -sS -H @<(H) $API/<bucket>/usage                  # payloadSize, objectCount; one call per bucket
```

The domain's root must answer `404` with Cloudflare's "Not Found" page: a
public bucket never lists its objects. Then a test object, written with the
new token under `_infra-check/`, must read back through the domain with its
`Cache-Control` unchanged, first as `cf-cache-status: MISS` and then as
`HIT`. The `.jpg`, `.png`, `.webp` and `.pdf` extensions are in Cloudflare's
default cached list, and a Free zone obeys the object's own `Cache-Control`,
so no cache rule is needed. A key without one of the default extensions would
need one.

```sh
K="$(rbw get --field access_key_id kluster/<client>-r2-media | tr -d '\n')"
S="$(rbw get --field secret_access_key kluster/<client>-r2-media | tr -d '\n')"
s3() { env -i HOME=$HOME PATH=$PATH AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null \
  AWS_DEFAULT_REGION=auto AWS_REQUEST_CHECKSUM_CALCULATION=when_required \
  AWS_ACCESS_KEY_ID="$K" AWS_SECRET_ACCESS_KEY="$S" \
  aws s3api --endpoint-url https://$A.r2.cloudflarestorage.com "$@"; }
s3 put-object --bucket <client>-media --key _infra-check/check.jpg --body check.jpg \
  --content-type image/jpeg --cache-control 'public, max-age=31536000, immutable'
curl -sSI https://media.client.example/_infra-check/check.jpg   # twice: MISS, then HIT
s3 delete-object --bucket <client>-media --key _infra-check/check.jpg
```

The token's scope is proven by its behaviour: `s3 list-objects-v2 --bucket
<b> --max-keys 1` succeeds on `<client>-media` and answers `AccessDenied` on
every other bucket of the account, including the platform's state and backup
buckets and the client's staging bucket. On 2026-12-11 both alarmi tokens
listed their own bucket and were refused on the other six.

🔴 A deleted object stays at its address in Cloudflare's cache. After the
test object was deleted and the bucket listed no key, `media.alarmi.mk` still
answered `200` with `cf-cache-status: HIT`. Random keys that no page links
keep a removed file out of sight, but a file that must really disappear needs
a cache purge by URL, which takes a separate token with Cache Purge on the
client's zone.

The bucket has no backup of its own: R2 keeps no old versions. The copy is
the [client media backup Plan](../plans/client-media-backup-each-client-bucket-has-an-off-account-copy.md).
