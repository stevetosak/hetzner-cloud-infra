#!/bin/sh
# The CronJob `media-copy` (cronjob.yaml): it makes each Scaleway bucket in
# `buckets` equal to its R2 bucket. An object deleted from R2 is deleted from
# the copy too; the copy's versioning keeps its old version for 90 days.
#
# A bucket that fails does not stop the others. The log names buckets, counts
# and errors, never an object key.
#
# Exit 0: every bucket was copied.
# Exit 1: at least one was not. The failed Job raises KubeJobFailed, and
# ClientMediaCopyLate follows when no run succeeds for 30 hours.
#
# POSIX sh and BusyBox: the rclone image holds nothing else. The remotes `r2`
# and `scw` come from RCLONE_CONFIG_* in cronjob.yaml.
set -u

: "${BUCKETS:=/copy/buckets}"
: "${WORK:=/tmp}"

# Objects and bytes of a bucket, as "<count> <bytes>"; nothing when it cannot
# be listed.
size() {
  rclone size --json --use-json-log "$1" 2>"$WORK/log" |
    sed -nE 's/^\{"count":([0-9]+),"bytes":([0-9]+).*/\1 \2/p'
}

# A total from rclone's closing statistics. rclone logs them after a run
# without errors only when --stats is not 0.
total() {
  sed -nE "s/.*\"stats\":\{.*\"$1\":([0-9]+).*/\1/p" "$WORK/log" | tail -n 1
}

# The errors of the last rclone call. An object's name is in its own field,
# which is not printed; inside a message it is part of a path or a URL, so
# every word with a slash is cut.
errors() {
  sed -nE 's/.*"level":"(error|critical|alert|emergency)","msg":"(([^"\\]|\\.)*)".*/\2/p' "$WORK/log" |
    sed -E 's#[^ "]*/[^ "]*#(path)#g' | sort | uniq -c | sort -rn | head -n 10
}

fail() { # <bucket> <reason>
  echo "$1: FAILED: $2" >&2
  errors >&2
  return 1
}

copy() { # <R2 bucket> <Scaleway bucket> <deletes allowed>
  : >"$WORK/log"
  case "$3" in
    '' | *[!0-9]*) fail "$1" "its line in the list is not '<R2 bucket> <Scaleway bucket> <deletes allowed>'"; return ;;
  esac
  source=$(size "r2:$1")
  [ -n "$source" ] || { fail "$1" "the R2 bucket cannot be listed"; return; }
  target=$(size "scw:$2")
  [ -n "$target" ] || { fail "$1" "its copy $2 cannot be listed"; return; }
  if [ "${source%% *}" -eq 0 ] && [ "${target%% *}" -gt 0 ]; then
    fail "$1" "the R2 bucket lists no object and its copy holds ${target%% *}; nothing was deleted"
    return
  fi

  # --checksum: compare size and MD5, which a listing already holds; the
  # default compares times and needs one request for each object.
  # --metadata: keep Cache-Control with Content-Type, for a restore.
  rclone sync "r2:$1" "scw:$2" --checksum --metadata --fast-list \
    --max-delete "$3" --stats 1h --log-level INFO --use-json-log 2>"$WORK/log"
  code=$?
  echo "$1: $(total transfers) copied, $(total deletes) deleted from the copy"
  [ "$code" -eq 0 ] || { fail "$1" "rclone sync ended with exit code $code (7: more than $3 deletes, or another fatal error)"; return; }

  source=$(size "r2:$1")
  target=$(size "scw:$2")
  [ -n "$source" ] && [ -n "$target" ] || { fail "$1" "the buckets cannot be counted after the copy"; return; }
  echo "$1: ${source%% *} objects, ${source##* } bytes; $2: ${target%% *} objects, ${target##* } bytes"
}

listed=0
failed=
while read -r source_bucket target_bucket deletes rest; do
  case "$source_bucket" in '' | '#'*) continue ;; esac
  listed=$((listed + 1))
  copy "$source_bucket" "${target_bucket:-}" "${rest:+x}${deletes:-}" </dev/null || failed="$failed $source_bucket"
done <"$BUCKETS"

[ "$listed" -gt 0 ] || { echo "no bucket in $BUCKETS" >&2; exit 1; }
[ -z "$failed" ] || { echo "not copied:$failed" >&2; exit 1; }
echo "$listed of $listed buckets copied"
