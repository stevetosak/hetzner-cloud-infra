// Runs copy.sh with the rclone of cronjob.yaml's image, the buckets being
// folders: the remotes `r2` and `scw` are aliases of two directories. Needs
// docker.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const HERE = dirname(fileURLToPath(import.meta.url))
const IMAGE = readFileSync(join(HERE, '../cronjob.yaml'), 'utf8').match(/image: (rclone\/rclone:\S+)/)[1]

// Makes the buckets {name: {key: content}} under r2/ and scw/ and runs the
// script on `list`. `rclone` is a stand-in for the binary, or the real one.
function run({ r2 = {}, scw = {}, list, rclone }) {
  const work = mkdtempSync(join(tmpdir(), 'media-copy-'))
  for (const [remote, buckets] of Object.entries({ r2, scw })) {
    mkdirSync(join(work, remote))
    for (const [bucket, objects] of Object.entries(buckets)) {
      mkdirSync(join(work, remote, bucket))
      for (const [key, content] of Object.entries(objects)) {
        mkdirSync(dirname(join(work, remote, bucket, key)), { recursive: true })
        writeFileSync(join(work, remote, bucket, key), content)
      }
    }
  }
  writeFileSync(join(work, 'buckets'), list)
  mkdirSync(join(work, 'bin'))
  if (rclone) {
    writeFileSync(join(work, 'bin/rclone'), rclone)
    chmodSync(join(work, 'bin/rclone'), 0o755)
  }
  const env = {
    BUCKETS: '/work/buckets', RCLONE_CONFIG: '/tmp/rclone.conf', HOME: '/tmp',
    RCLONE_CONFIG_R2_TYPE: 'alias', RCLONE_CONFIG_R2_REMOTE: '/work/r2',
    RCLONE_CONFIG_SCW_TYPE: 'alias', RCLONE_CONFIG_SCW_REMOTE: '/work/scw',
    PATH: '/work/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin',
  }
  const r = spawnSync('docker', [
    'run', '--rm', '--network', 'none', '--user', `${process.getuid()}:${process.getgid()}`,
    '-v', `${work}:/work`, '-v', `${HERE}:/copy:ro`,
    ...Object.entries(env).flatMap(([k, v]) => ['-e', `${k}=${v}`]),
    '--entrypoint', 'sh', IMAGE, '/copy/copy.sh',
  ], { encoding: 'utf8' })
  const keys = bucket => readdirSync(join(work, 'scw', bucket), { recursive: true, withFileTypes: true })
    .filter(e => e.isFile()).map(e => join(e.parentPath, e.name).slice(join(work, 'scw', bucket).length + 1)).sort()
  return { ...r, log: r.stdout + r.stderr, keys }
}

const files = (n, prefix = 'products/1') => Object.fromEntries(Array.from({ length: n }, (_, i) => [`${prefix}/${i}.jpg`, `image ${i}`]))

test('a new object is copied, a deleted one is deleted from the copy, and the log has the counts but no key', () => {
  const r = run({
    r2: { shop: { 'products/1/abc/480.jpg': 'one', 'documents/2/def.pdf': 'two' } },
    scw: { 'tosak-shop': { 'products/1/abc/480.jpg': 'one', 'products/9/gone/480.jpg': 'old' } },
    list: 'shop tosak-shop 5\n',
  })
  assert.equal(r.status, 0, r.log)
  assert.deepEqual(r.keys('tosak-shop'), ['documents/2/def.pdf', 'products/1/abc/480.jpg'])
  assert.match(r.stdout, /^shop: 1 copied, 1 deleted from the copy$/m)
  assert.match(r.stdout, /^shop: 2 objects, 6 bytes; tosak-shop: 2 objects, 6 bytes$/m)
  assert.match(r.stdout, /^1 of 1 buckets copied$/m)
  assert.doesNotMatch(r.log, /products|documents|\.jpg|\.pdf/)
})

test('more deletes than the limit: the run stops there and fails, and the rest of the copy stays', () => {
  const r = run({ r2: { shop: files(1) }, scw: { 'tosak-shop': files(10) }, list: 'shop tosak-shop 3\n' })
  assert.equal(r.status, 1, r.log)
  assert.equal(r.keys('tosak-shop').length, 7)
  assert.match(r.stderr, /shop: FAILED: rclone sync ended with exit code 7/)
  assert.match(r.stderr, /--max-delete threshold reached/)
})

test('an empty source and a copy with objects: nothing is deleted', () => {
  const r = run({ r2: { shop: {} }, scw: { 'tosak-shop': files(2) }, list: 'shop tosak-shop 5\n' })
  assert.equal(r.status, 1, r.log)
  assert.equal(r.keys('tosak-shop').length, 2)
  assert.match(r.stderr, /shop: FAILED: the R2 bucket lists no object and its copy holds 2; nothing was deleted/)
})

test('an empty source and an empty copy: a new client bucket passes', () => {
  const r = run({ r2: { shop: {} }, scw: { 'tosak-shop': {} }, list: 'shop tosak-shop 5\n' })
  assert.equal(r.status, 0, r.log)
  assert.match(r.stdout, /^shop: 0 copied, 0 deleted from the copy$/m)
})

test('a bucket that cannot be listed does not stop the next one, and the run still fails', () => {
  const r = run({
    r2: { second: files(2) }, scw: { 'tosak-first': files(2), 'tosak-second': {} },
    list: '# a comment\n\nfirst tosak-first 5\nsecond tosak-second 5\n',
  })
  assert.equal(r.status, 1, r.log)
  assert.match(r.stderr, /first: FAILED: the R2 bucket cannot be listed/)
  assert.match(r.stderr, /directory not found/)
  assert.match(r.stderr, /^not copied: first$/m)
  assert.equal(r.keys('tosak-first').length, 2)
  assert.equal(r.keys('tosak-second').length, 2)
})

test('a line that is not three fields fails and copies nothing', () => {
  for (const list of ['shop tosak-shop\n', 'shop tosak-shop many\n', 'shop tosak-shop 5 6\n']) {
    const r = run({ r2: { shop: files(1) }, scw: { 'tosak-shop': {} }, list })
    assert.equal(r.status, 1, r.log)
    assert.match(r.stderr, /shop: FAILED: its line in the list is not/)
    assert.deepEqual(r.keys('tosak-shop'), [])
  }
})

test('a list without a bucket fails: the copy would pass and copy nothing', () => {
  const r = run({ list: '# nothing\n' })
  assert.equal(r.status, 1, r.log)
  assert.match(r.stderr, /no bucket in/)
})

test("an error keeps its message and loses the object's key and URL", () => {
  const line = {
    time: '2026-12-12T02:30:00Z', level: 'error',
    msg: 'Failed to copy: Get "https://x.r2.cloudflarestorage.com/shop/products/1/abc/480.jpg?x-id=GetObject": dial tcp: i/o timeout',
    object: 'products/1/abc/480.jpg', objectType: '*s3.Object', source: 'operations/copy.go:1',
  }
  const r = run({
    list: 'shop tosak-shop 5\n',
    rclone: `#!/bin/sh\ncase "$1" in size) echo '{"count":1,"bytes":3,"sizeless":0}' ;; *) echo '${JSON.stringify(line)}' >&2; exit 1 ;; esac\n`,
  })
  assert.equal(r.status, 1, r.log)
  assert.match(r.stderr, /Failed to copy: Get .*\(path\).*: dial tcp:/)
  assert.doesNotMatch(r.log, /products|480|x-id/)
})

test('the list: three fields a line, no bucket twice, and no source that is also a copy', () => {
  const lines = readFileSync(join(HERE, 'buckets'), 'utf8').split('\n').filter(l => l.trim() && !l.startsWith('#'))
  assert.ok(lines.length > 0)
  for (const l of lines) assert.match(l, /^[a-z0-9][a-z0-9-]+ tosak-[a-z0-9-]+ [1-9][0-9]*$/)
  const names = lines.flatMap(l => l.split(' ').slice(0, 2))
  assert.equal(new Set(names).size, names.length)
})
