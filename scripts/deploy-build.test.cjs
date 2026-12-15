const { test } = require('node:test');
const assert = require('node:assert/strict');
const { mkdtempSync, mkdirSync, copyFileSync, writeFileSync, readFileSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const { join, resolve } = require('node:path');
const { spawnSync } = require('node:child_process');

function deployment(t, failure = '') {
  const root = mkdtempSync(join(tmpdir(), 'tokenhub-deploy-build-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const scripts = join(root, 'scripts'), bin = join(root, 'bin'), log = join(root, 'docker.log');
  mkdirSync(scripts); mkdirSync(bin);
  for (const name of ['deploy_token.sh', 'compose_up_with_minio_recovery.sh']) {
    copyFileSync(resolve(__dirname, name), join(scripts, name));
  }
  writeFileSync(join(root, '.env'), '');
  const mock = (name, source) => writeFileSync(join(bin, name), `#!/usr/bin/env bash\nset -eu\n${source}\n`, { mode: 0o755 });
  mock('docker', `printf '%s\\n' "$*" >> "$DEPLOY_BUILD_LOG"
case " $* " in
  *" info --format "*) echo /var/lib/docker ;;
  *" config --format json "*) echo '{"name":"tokstudio-test","services":{"api":{"image":"tokenhub-backend:local"}}}' ;;
  *" image inspect "*) [[ "$DEPLOY_BUILD_FAILURE" == preloaded ]] ;;
  *" build "*) if [ "$DEPLOY_BUILD_FAILURE" = build ]; then exit 71; fi ;;
  *" ps --status running -q api worker "*) printf '%s\\n' old-api old-worker ;;
  *" exec -T postgres psql "*)
    case "$DEPLOY_BUILD_FAILURE" in
      legacy|rollback) echo legacy ;;
      committed) if grep -q 'run --rm migrate' "$DEPLOY_BUILD_LOG"; then echo current; else echo legacy; fi ;;
      unconfirmed) if grep -q 'run --rm migrate' "$DEPLOY_BUILD_LOG"; then exit 70; else echo legacy; fi ;;
      invalid) echo unknown ;;
      *) echo current ;;
    esac ;;
  *" run --rm migrate "*) case "$DEPLOY_BUILD_FAILURE" in migrate|rollback|committed|unconfirmed) exit 72 ;; esac ;;
esac`);
  mock('git', 'echo "$DEPLOY_SHA"');
  mock('df', `space=19000000
if [[ "$2" == /var/lib/docker && ("$DEPLOY_BUILD_FAILURE" == low-docker || "$DEPLOY_BUILD_FAILURE" == preloaded) ]]; then space=4100000; fi
printf "Filesystem 1024-blocks Used Available Capacity Mounted\\nmock 20000000 1000000 %s 5%% /\\n" "$space"`);
  mock('curl', `output= format= address= url=
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) output=$2; shift ;;
    -w) format=$2; shift ;;
    --resolve) address=$2; shift ;;
    --max-time|--noproxy) shift ;;
    -sS) ;;
    https://test.tokpath.com/*) url=$1 ;;
    *) exit 70 ;;
  esac
  shift
done
[[ -n "$output" && "$format" == '%{http_code}' && "$address" == 'test.tokpath.com:443:127.0.0.1' ]] || exit 70
status=200
case "$url" in
  */healthz)
    body='{"status":"ok"}'
    if [[ "$DEPLOY_BUILD_FAILURE" == redirect ]]; then status=308; fi ;;
  */readyz)
    body='{"status":"ready"}'
    if [[ "$DEPLOY_BUILD_FAILURE" == readiness ]]; then body='{"status":"ok"}'; fi ;;
  https://test.tokpath.com/)
    body='<html><script src="/_next/main.js"></script><div id="site-content">TokenHub</div></html>'
    if [[ "$DEPLOY_BUILD_FAILURE" == homepage ]]; then body='<html>Unexpected proxy page</html>'; fi ;;
  *) exit 70 ;;
esac
printf '%s' "$body" > "$output"
printf '%s' "$status"`);
  // Check each deterministic probe result once and fast-forward the retry delay.
  mock('seq', 'printf "%s\\n" 1');
  mock('sleep', 'exit 0');
  const shared = join(root, 'shared-caddy');
  mkdirSync(join(root, 'deploy'));
  writeFileSync(join(root, 'deploy', 'caddy-test.tokpath.com.caddy'), 'test.tokpath.com {}\n');
  writeFileSync(shared, 'www.tokpath.com {}\n');
  const result = spawnSync('bash', [join(scripts, 'deploy_token.sh')], {
    encoding: 'utf8',
    env: { ...process.env, PATH: `${bin}:${process.env.PATH}`, NOVA_CADDY: shared, DEPLOY_BUILD_LOG: log, DEPLOY_BUILD_FAILURE: failure, DEPLOY_SHA: '1'.repeat(40), TOKENHUB_RESET_PREVIEW_MINIO_VOLUME: '0' },
  });
  assert.equal(readFileSync(shared, 'utf8'), 'www.tokpath.com {}\n', 'preview must never edit the shared proxy');
  return { result, commands: readFileSync(log, 'utf8').trim().split('\n') };
}

test('deployment builds once, migrates, then starts the already-built images', t => {
  const { result, commands } = deployment(t);
  assert.equal(result.status, 0, result.stderr);
  assert.ok(!commands.some(line => line.includes('exec caddy')), 'test deployment never reloads the shared proxy');
  const builds = commands.filter(line => line.includes(' build '));
  assert.equal(builds.length, 1);
  assert.ok(builds[0].endsWith(' build api web'));
  const migration = commands.findIndex(line => line.endsWith(' run --rm migrate'));
  const startup = commands.findIndex(line => line.endsWith(' up --no-build -d'));
  assert.ok(migration > commands.indexOf(builds[0]));
  assert.ok(startup > migration);
  assert.equal(commands.some(line => line.includes(' up --build ')), false);
  assert.ok(commands.findIndex(line => line.endsWith(' worker /worker --healthcheck')) > startup);
  assert.ok(commands.at(-1).endsWith(' worker /worker --release-check'));
});
test('a preloaded pair for the checked-out commit needs no shared host build', t => {
  const { result, commands } = deployment(t, 'preloaded');
  const sha = '1'.repeat(40);
  assert.equal(result.status, 0, result.stderr);
  assert.ok(commands.includes('image tag tokenhub-backend:test-' + sha + ' tokenhub-backend:local'));
  assert.ok(commands.includes('image tag tokstudio-test-web:release-' + sha + ' tokstudio-test-web'));
  assert.ok(!commands.some(line => line.includes(' build ')));
  assert.ok(commands.at(-1).endsWith(' worker /worker --release-check'));
});

test('a large data disk cannot mask a low Docker disk', t => {
  const { result, commands } = deployment(t, 'low-docker');
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /Docker disk/);
  assert.ok(!commands.some(line => / build | up |run --rm migrate/.test(line)));
});

for (const failure of ['build', 'migrate']) test(`a failed ${failure} cannot replace running services`, t => {
  const { result, commands } = deployment(t, failure);
  assert.notEqual(result.status, 0);
  assert.equal(commands.some(line => line.includes(' up --no-build ')), false);
  assert.equal(commands.some(line => /volume rm|\bdown\b/.test(line)), false);
});

for (const [failure, description] of [
  ['redirect', 'a health probe redirect'],
  ['readiness', 'an incorrect readiness status in a 200 response'],
  ['homepage', 'a proxy error page in a 200 response'],
]) test(`deployment rejects ${description}`, t => {
  const { result, commands } = deployment(t, failure);
  assert.equal(result.status, 1, result.stderr);
  assert.match(result.stderr, /Preview did not become ready/);
  assert.ok(commands.some(line => line.endsWith(' up --no-build -d')));
  assert.equal(commands.some(line => / worker \/worker --(?:healthcheck|release-check)$/.test(line)), false);
});

test('one-time ATG cutover pauses only the current preview writers after building', t => {
  const { result, commands } = deployment(t, 'legacy');
  assert.equal(result.status, 0, result.stderr);
  const stop = commands.indexOf('stop --time 60 old-api old-worker');
  const ddl = commands.join('\n');
  assert.match(ddl, /pg_advisory_lock\(8817260142\)/);
  assert.match(ddl, /public\.ledger_grants.*IS NOT NULL.*public\.history_orders.*IS NULL/);
  assert.doesNotMatch(ddl, /public\.atg_cutover/);
  assert.ok(stop > commands.findIndex(line => line.includes(' build ')));
  assert.ok(stop < commands.findIndex(line => line.endsWith(' run --rm migrate')));
  assert.equal(commands.some(line => line.startsWith('start ')), false);
  assert.equal(deployment(t).commands.some(line => line.startsWith('stop ')), false);
});

test('only confirmed ATG transaction rollback resumes the original writers', t => {
  for (const scenario of ['rollback', 'committed', 'unconfirmed']) {
    const { result, commands } = deployment(t, scenario);
    assert.notEqual(result.status, 0);
    assert.ok(commands.includes('stop --time 60 old-api old-worker'));
    assert.equal(commands.includes('start old-api old-worker'), scenario === 'rollback');
    assert.equal(commands.some(line => line.includes(' up --no-build ')), false);
  }
});

test('unrecognized preview schema cannot start the migrator or replace containers', t => {
  const { result, commands } = deployment(t, 'invalid');
  assert.notEqual(result.status, 0);
  assert.equal(commands.some(line => /^(stop|start) |run --rm migrate|up --no-build/.test(line)), false);
});
