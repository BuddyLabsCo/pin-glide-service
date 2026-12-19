import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const compose = fileURLToPath(new URL('../../deploy/compose/docker-compose.yml', import.meta.url));
const providerVariables = [
  'CASDOOR_ISSUER',
  'CASDOOR_ORGANIZATION',
  'CASDOOR_CLIENT_ID',
  'CASDOOR_CLIENT_SECRET_FILE',
  'CASDOOR_WEBHOOK_SECRET_FILE',
];

function composeServices(provider) {
  const env = {
    ...process.env,
    COMPOSE_PROJECT_NAME: 'pin-glide-config-test',
    RELEASE: '0.1.0',
    POSTGRES_USER: 'pin_glide',
    POSTGRES_PASSWORD: 'test-password',
    BAILIAN_API_KEY: 'test-parent-key',
  };
  for (const name of providerVariables) delete env[name];
  Object.assign(env, provider);

  const result = spawnSync('docker', [
    'compose', '--env-file', '/dev/null', '-f', compose, 'config', '--format', 'json',
  ], { env, encoding: 'utf8' });
  assert.equal(result.status, 0, result.stderr);
  return JSON.parse(result.stdout).services;
}

const configured = provider => composeServices(provider).api;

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
