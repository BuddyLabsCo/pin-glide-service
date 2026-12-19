import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { chmodSync, cpSync, mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { basename, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const compose = join(root, 'deploy/compose/docker-compose.yml');

test('a recreated Compose API reads independently rotated Casdoor files as its runtime user', t => {
  const directory = mkdtempSync(join(tmpdir(), 'pin-glide-mount-check-'));
  t.after(() => rmSync(directory, { recursive: true, force: true }));
  const name = basename(directory).toLowerCase();
  const image = `${name}:test`;
  const context = join(directory, 'build');
  mkdirSync(context);
  for (const source of ['go.mod', 'go.sum', 'cmd', 'internal']) {
    cpSync(join(root, source), join(context, source), { recursive: true });
  }

  const client = join(directory, 'client');
  const webhook = join(directory, 'webhook');
  const override = join(directory, 'compose.json');
  writeFileSync(override, JSON.stringify({ services: { api: { image } } }));
  const env = {
    ...Object.fromEntries(Object.entries(process.env).filter(([key]) =>
      !/^(?:COMPOSE_|RELEASE$|PIN_GLIDE_|POSTGRES_|BAILIAN_|WECHAT_|QQ_|CASDOOR_)/.test(key))),
    COMPOSE_PROJECT_NAME: name,
    RELEASE: '0.1.0',
    POSTGRES_USER: 'pin_glide',
    POSTGRES_PASSWORD: 'rotation-fixture-db',
    BAILIAN_API_KEY: 'rotation-fixture-model',
    CASDOOR_CLIENT_SECRET_FILE: client,
    CASDOOR_WEBHOOK_SECRET_FILE: webhook,
  };
  const docker = (...args) => {
    const result = spawnSync('docker', args, { env, encoding: 'utf8', timeout: 300_000 });
    assert.equal(result.status, 0, result.error || result.stderr);
    return result.stdout.trim();
  };
  const runCompose = (...args) => docker('compose', '--env-file', '/dev/null', '-f', compose, '-f', override, ...args);
  docker('build', '--quiet', '--tag', image, '--file', join(root, 'deploy/compose/api.Dockerfile'), context);
  const replaceSecret = (filename, value) => {
    const replacement = join(directory, 'replacement');
    // The private directory protects the files on the host. Inside the container
    // the mounted files are readable by the API image's unprivileged user.
    writeFileSync(replacement, value);
    chmodSync(replacement, 0o644);
    renameSync(replacement, filename);
  };
  const readMountedSecrets = () => runCompose('run', '--rm', '--no-deps', '--pull', 'never', '--entrypoint', 'sh',
    'api', '-ec', 'test "$(id -u)" -ne 0; cat /run/secrets/casdoor_client_secret /run/secrets/casdoor_webhook_secret');

  try {
    replaceSecret(client, 'client-v1\n');
    replaceSecret(webhook, 'webhook-v1\n');
    assert.equal(readMountedSecrets(), 'client-v1\nwebhook-v1');
    replaceSecret(client, 'client-v2\n');
    assert.equal(readMountedSecrets(), 'client-v2\nwebhook-v1');
    replaceSecret(webhook, 'webhook-v2\n');
    assert.equal(readMountedSecrets(), 'client-v2\nwebhook-v2');
  } finally {
    try {
      runCompose('down', '--volumes');
    } finally {
      docker('image', 'rm', image);
    }
  }
});
