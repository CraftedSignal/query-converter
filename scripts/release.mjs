import { pathToFileURL } from 'node:url';
import semanticRelease, { getLogger, resolveConfig, resolveEnvCi } from '@semantic-release/core';

export async function runRelease({
  cwd = process.cwd(),
  env = process.env,
  stdout = process.stdout,
  stderr = process.stderr,
  dryRun = false,
  runtimeOptions = {},
} = {}) {
  if (!dryRun && (
    env.GITHUB_ACTIONS !== 'true' ||
    env.GITHUB_REPOSITORY !== 'CraftedSignal/query-converter' ||
    env.GITHUB_REF !== 'refs/heads/main' ||
    !['push', 'workflow_dispatch'].includes(env.GITHUB_EVENT_NAME)
  )) {
    throw new Error('Publication requires a trusted main workflow after verification');
  }
  const context = {
    cwd,
    env: { ...env },
    stdout,
    stderr,
    envCi: resolveEnvCi({ cwd, env }),
    logger: getLogger({ stdout, stderr }),
  };
  const { options, plugins } = await resolveConfig(context, {
    ...runtimeOptions,
    dryRun,
  }, { buildPlugins: true });
  return semanticRelease({ context: { ...context, options }, plugins });
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const args = process.argv.slice(2);
  if (args.some((arg) => arg !== '--dry-run')) throw new Error('Only --dry-run is supported');
  await runRelease({ dryRun: args.includes('--dry-run') });
}
