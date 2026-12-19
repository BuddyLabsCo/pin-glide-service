import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { cpSync, mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { basename, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const root = fileURLToPath(new URL('../..', import.meta.url));
const compose = fileURLToPath(new URL('../../deploy/compose/docker-compose.yml', import.meta.url));
const providerVariables = [
  'WECHAT_APP_ID',
  'WECHAT_APP_SECRET',
  'QQ_APP_ID',
  'QQ_APP_KEY',
  'CASDOOR_ISSUER',
  'CASDOOR_ORGANIZATION',
  'CASDOOR_CLIENT_ID',
  'CASDOOR_CLIENT_SECRET_FILE',
  'CASDOOR_WEBHOOK_SECRET_FILE',
];

function composeEnvironment(overrides) {
  const env = {
    ...process.env,
    COMPOSE_PROJECT_NAME: 'pin-glide-config-test',
    RELEASE: '0.1.0',
    POSTGRES_USER: 'pin_glide',
    POSTGRES_PASSWORD: 'test-password',
    BAILIAN_API_KEY: 'test-parent-key',
  };
  for (const name of providerVariables) delete env[name];
  return { ...env, ...overrides };
}

function composeServices(provider) {
  const env = composeEnvironment(provider);

  const result = spawnSync('docker', [
    'compose', '--env-file', '/dev/null', '-f', compose, 'config', '--format', 'json',
  ], { env, encoding: 'utf8' });
  assert.equal(result.status, 0, result.stderr);
  return JSON.parse(result.stdout).services;
}

const configured = provider => composeServices(provider).api;

test('Compose interpolates every supported identity-provider startup matrix', () => {
  const cases = [
    {
      name: 'neither provider configured',
      env: {},
      want: {},
    },
    {
      name: 'only WeChat configured',
      env: {
        WECHAT_APP_ID: 'wx-app',
        WECHAT_APP_SECRET: 'wx-secret',
      },
      want: {
        PIN_GLIDE_WECHAT_APP_ID: 'wx-app',
        PIN_GLIDE_WECHAT_APP_SECRET: 'wx-secret',
      },
    },
    {
      name: 'only QQ configured',
      env: {
        QQ_APP_ID: 'qq-app',
        QQ_APP_KEY: 'qq-app-key',
      },
      want: {
        PIN_GLIDE_QQ_APP_ID: 'qq-app',
        PIN_GLIDE_QQ_APP_KEY: 'qq-app-key',
      },
    },
    {
      name: 'both providers configured',
      env: {
        WECHAT_APP_ID: 'wx-app',
        WECHAT_APP_SECRET: 'wx-secret',
        QQ_APP_ID: 'qq-app',
        QQ_APP_KEY: 'qq-app-key',
      },
      want: {
        PIN_GLIDE_WECHAT_APP_ID: 'wx-app',
        PIN_GLIDE_WECHAT_APP_SECRET: 'wx-secret',
        PIN_GLIDE_QQ_APP_ID: 'qq-app',
        PIN_GLIDE_QQ_APP_KEY: 'qq-app-key',
      },
    },
    {
      name: 'WeChat partially configured',
      env: {
        WECHAT_APP_ID: 'wx-app',
      },
      want: {
        PIN_GLIDE_WECHAT_APP_ID: 'wx-app',
      },
    },
    {
      name: 'QQ partially configured',
      env: {
        QQ_APP_KEY: 'qq-app-key',
      },
      want: {
        PIN_GLIDE_QQ_APP_KEY: 'qq-app-key',
      },
    },
  ];

  const variables = [
    'PIN_GLIDE_WECHAT_APP_ID',
    'PIN_GLIDE_WECHAT_APP_SECRET',
    'PIN_GLIDE_QQ_APP_ID',
    'PIN_GLIDE_QQ_APP_KEY',
  ];
  for (const item of cases) {
    const api = configured(item.env);
    for (const name of variables) {
      assert.equal(api.environment[name] ?? '', item.want[name] ?? '', `${item.name}: ${name}`);
    }
  }
});

test('Compose publishes the adopted LAN API port while keeping the container listener unchanged', () => {
  const api = configured({});
  assert.equal(api.environment.PIN_GLIDE_API_ADDRESS, ':8080');
  assert.deepEqual(api.ports, [{
    mode: 'ingress',
    target: 8080,
    published: '33489',
    protocol: 'tcp',
    host_ip: '0.0.0.0',
  }]);
});

test('Compose accepts a loopback bind for an isolated local smoke installation', () => {
  const api = configured({ PIN_GLIDE_API_BIND: '127.0.0.1' });
  assert.equal(api.ports[0].host_ip, '127.0.0.1');
});

test('Compose passes public Casdoor configuration and mounts the two protected files only on API', () => {
  const services = composeServices({
    CASDOOR_ISSUER: 'https://id.example.test',
    CASDOOR_ORGANIZATION: 'buddylabs',
    CASDOOR_CLIENT_ID: 'shared-test-client',
    CASDOOR_CLIENT_SECRET_FILE: '/srv/protected/client',
    CASDOOR_WEBHOOK_SECRET_FILE: '/srv/protected/webhook',
  });
  assert.deepEqual(Object.keys(services).sort(), ['api', 'db-tools', 'postgres']);
  assert.deepEqual(Object.fromEntries(Object.entries(services.api.environment)
    .filter(([name]) => name.includes('CASDOOR'))), {
    PIN_GLIDE_CASDOOR_ISSUER: 'https://id.example.test',
    PIN_GLIDE_CASDOOR_ORGANIZATION: 'buddylabs',
    PIN_GLIDE_CASDOOR_CLIENT_ID: 'shared-test-client',
  });
  for (const [source, target] of [
    ['/srv/protected/client', '/run/secrets/casdoor_client_secret'],
    ['/srv/protected/webhook', '/run/secrets/casdoor_webhook_secret'],
  ]) {
    const mount = services.api.volumes.find(volume => volume.target === target);
    assert.equal(mount?.type, 'bind');
    assert.equal(mount.source, source);
    assert.equal(mount.read_only, true);
    assert.equal(mount.bind?.create_host_path ?? false, false);
    for (const service of [services.postgres, services['db-tools']]) {
      assert.ok(!(service.volumes ?? []).some(volume => volume.source === source || volume.target === target));
      assert.ok(!Object.keys(service.environment).some(name => name.includes('CASDOOR')));
    }
  }
});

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
  const env = composeEnvironment({
    COMPOSE_PROJECT_NAME: name,
    CASDOOR_CLIENT_SECRET_FILE: client,
    CASDOOR_WEBHOOK_SECRET_FILE: webhook,
  });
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
    writeFileSync(replacement, value, { mode: 0o644 });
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
