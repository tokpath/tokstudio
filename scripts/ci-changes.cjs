#!/usr/bin/env node
// Only skip a suite when every changed path is known to be unrelated to it.
// Missing history, new branches and unrecognised shared files run both suites.
const { execFileSync } = require('node:child_process');
const { appendFileSync } = require('node:fs');

function classify(paths) {
  if (!paths.length) return { backend: true, frontend: true };
  let backend = false, frontend = false;
  for (const path of paths) {
    if (path.startsWith('backend/')) {
      backend = true;
      if (path.startsWith('backend/openapi/')) frontend = true;
    } else if (path.startsWith('web/')) {
      frontend = true;
      // These sources also generate messages embedded in the Go API.
      if (path.startsWith('web/locales/') || path === 'web/scripts/sync-i18n.mjs') backend = true;
    } else if (path.startsWith('docs/') || /^(README|DESIGN|AGENTS|CHANGELOG)\.md$/.test(path)) {
      continue;
    } else {
      return { backend: true, frontend: true };
    }
  }
  return { backend, frontend };
}

function changes(base, head, capture = execFileSync) {
  if (![base, head].every(sha => /^[0-9a-f]{40}$/.test(sha || '') && !/^0+$/.test(sha))) {
    return { backend: true, frontend: true };
  }
  try {
    // A move across directories affects both its old and new scopes.
    const paths = capture('git', ['diff', '--name-only', '--no-renames', '-z', base, head], { encoding: 'utf8' }).split('\0').filter(Boolean);
    return classify(paths);
  } catch {
    return { backend: true, frontend: true };
  }
}

// A lockfile fix can supersede a failed or cancelled release which also
// changed the API. Its immediate parent is not a tested baseline in that case.
function releaseChanges(env, capture = execFileSync) {
  const {CI_BASE_SHA: base, CI_HEAD_SHA: head} = env;
  const suites = changes(base, head, capture);
  if (suites.backend && suites.frontend || env.GITHUB_EVENT_NAME !== 'push' ||
      env.GITHUB_REF !== 'refs/heads/release/v0.1.0') return suites;
  try {
    const path = `repos/${env.GITHUB_REPOSITORY}/actions/workflows/ci.yml/runs?event=push&head_sha=${base}&branch=release%2Fv0.1.0&per_page=1`;
    const {workflow_runs} = JSON.parse(capture('gh', ['api', path], {encoding: 'utf8', timeout: 15000}));
    if (workflow_runs[0]?.head_sha === base && workflow_runs[0].conclusion === 'success') return suites;
  } catch {
    // Missing Actions history runs the full suite as well.
  }
  return {backend: true, frontend: true};
}

module.exports = { classify, changes, releaseChanges };
if (require.main === module) {
  const result = releaseChanges(process.env);
  for (const [key, value] of Object.entries(result)) {
    console.log(`${key}=${value}`);
    if (process.env.GITHUB_OUTPUT) appendFileSync(process.env.GITHUB_OUTPUT, `${key}=${value}\n`);
  }
}
