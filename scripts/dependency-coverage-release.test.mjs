import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { Writable } from 'node:stream';
import test from 'node:test';

const root = fileURLToPath(new URL('../', import.meta.url));

// Test real release analysis against disposable repositories. GitHub publishing
// is the sole removed plugin: no credentials or network repositories are used.
for (const [message, expected, previous = '1.2.3'] of [
  ['fix: preserve quoted literals', '1.2.4'],
  ['feat: support another conversion', '1.3.0'],
  ['feat!: change the conversion response', '2.0.0'],
  ['docs: explain the supported subset', null],
  ['feat: launch the query converter', '1.0.0', null],
]) {
  test(`offline release dry run: ${message}`, async () => {
    let config;
    await assert.doesNotReject(async () => {
      config = JSON.parse(await readFile(path.join(root, '.releaserc.json'), 'utf8'));
    }, 'the release configuration must be available to the release engine');
    const { runRelease } = await import('./release.mjs');
    const fixture = await mkdtemp(path.join(tmpdir(), 'converter-release-'));
    const remote = path.join(fixture, 'remote.git');
    const cwd = path.join(fixture, 'work');
    const git = (...args) => execFileSync('git', args, {
      cwd: fixture,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
      env: { ...process.env, GIT_CONFIG_NOSYSTEM: '1' },
    });
    const silent = new Writable({ write(_chunk, _encoding, done) { done(); } });
    try {
      git('init', '--bare', '--initial-branch=main', remote);
      git('clone', remote, cwd);
      git('-C', cwd, 'config', 'user.name', 'Release fixture');
      git('-C', cwd, 'config', 'user.email', 'release-fixture@example.invalid');
      git('-C', cwd, 'commit', '--allow-empty', '-m', 'feat: initial fixture');
      if (previous) git('-C', cwd, 'tag', `v${previous}`);
      git('-C', cwd, 'commit', '--allow-empty', '-m', message);
      git('-C', cwd, 'push', '--set-upstream', 'origin', 'main', '--tags');
      const before = git('--git-dir', remote, 'show-ref');
      await writeFile(path.join(cwd, '.releaserc.json'), JSON.stringify({
        ...config,
        plugins: config.plugins.filter((plugin) =>
          (Array.isArray(plugin) ? plugin[0] : plugin) !== '@semantic-release/github'),
      }));
      const result = await runRelease({
        cwd,
        env: { PATH: process.env.PATH, HOME: fixture, GIT_CONFIG_NOSYSTEM: '1' },
        stdout: silent,
        stderr: silent,
        dryRun: true,
        runtimeOptions: { repositoryUrl: pathToFileURL(remote).href },
      });
      assert.equal(result ? result.nextRelease.version : null, expected);
      assert.equal(git('--git-dir', remote, 'show-ref'), before,
        'a dry run must not create release tags or change the remote');
    } finally {
      await rm(fixture, { recursive: true, force: true });
    }
  });
}

for (const changed of [
  { GITHUB_ACTIONS: 'false' },
  { GITHUB_REPOSITORY: 'someone/query-converter' },
  { GITHUB_REF: 'refs/heads/feature' },
  { GITHUB_EVENT_NAME: 'pull_request' },
]) {
  test(`publication refuses an untrusted context: ${JSON.stringify(changed)}`, async () => {
    const { runRelease } = await import('./release.mjs');
    await assert.rejects(runRelease({
      env: {
        GITHUB_ACTIONS: 'true',
        GITHUB_REPOSITORY: 'CraftedSignal/query-converter',
        GITHUB_REF: 'refs/heads/main',
        GITHUB_EVENT_NAME: 'push',
        ...changed,
      },
    }), /Publication requires a trusted main workflow/);
  });
}

const digest = 'a'.repeat(64);
for (const [image, expected] of [
  [`node:26.15.0-bookworm@sha256:${digest}`, '26.15.0'],
  [`node:27.2.3-bookworm@sha256:${digest}`, '27.2.3'],
  [`node:latest@sha256:${digest}`, null],
  ['node:26.15.0-bookworm', null],
  [`node:26.15-bookworm@sha256:${digest}`, null],
  [`node:26.15.0-bookworm@sha256:${digest};echo injected`, null],
  [`other/node:26.15.0-bookworm@sha256:${digest}`, null],
  [`node:26.15.0-bookworm@sha256:${digest}\nFROM node:27.2.3-bookworm@sha256:${digest}`, null],
  [`node:26.15.0-bookworm@sha256:${digest}\nFROM other/runtime:1`, null],
]) {
  test(`CI Node version derives safely from the devcontainer image: ${image}`, async () => {
    const fixture = await mkdtemp(path.join(tmpdir(), 'converter-node-'));
    const dockerfile = path.join(fixture, 'Dockerfile');
    try {
      await writeFile(dockerfile, `FROM ${image}\n`);
      const result = spawnSync('python3', [path.join(root, 'scripts/node-version.py'), dockerfile], {
        encoding: 'utf8',
      });
      if (expected) {
        assert.equal(result.status, 0, result.stderr);
        assert.equal(result.stdout, `${expected}\n`);
        const output = execFileSync('python3', [
          path.join(root, 'scripts/node-version.py'), dockerfile, '--github-output',
        ], { encoding: 'utf8' });
        assert.equal(output, `version=${expected}\n`);
      } else {
        assert.notEqual(result.status, 0);
        assert.equal(result.stdout, '', 'an invalid image must not write a workflow output');
        assert.match(result.stderr, /Expected one final Node image/);
      }
    } finally {
      await rm(fixture, { recursive: true, force: true });
    }
  });
}

test('the CI Node image belongs to the usable developer container', async () => {
  const config = JSON.parse(await readFile(path.join(root, '.devcontainer/devcontainer.json'), 'utf8'));
  const dockerfile = path.resolve(root, '.devcontainer', config.build.dockerfile);
  const explicit = execFileSync('python3', [path.join(root, 'scripts/node-version.py'), dockerfile], {
    encoding: 'utf8',
  });
  const canonical = execFileSync('python3', [path.join(root, 'scripts/node-version.py')], {
    encoding: 'utf8',
  });
  assert.equal(canonical, explicit,
    'CI and the actual developer container must use the same Node image');
});
