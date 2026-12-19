import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { PassThrough } from 'node:stream';
import test from 'node:test';

import { acquireEnvironmentLock } from './local-lock.mjs';
import { LocalEnvironment } from './local.mjs';
import { TARGET } from '../harness/target.mjs';

test('the environment lock is shared and refuses a second concurrent run', async () => {
  const child = () => {
    const process = new EventEmitter();
    process.stdout = new PassThrough();
    process.stderr = new PassThrough();
    process.stdin = new PassThrough();
    process.kill = () => {};
    return process;
  };
  const first = child();
  const second = child();
  const spawned = [];
  const spawnImpl = () => {
    const process = spawned.length === 0 ? first : second;
    spawned.push(process);
    return process;
  };
  const pendingFirst = acquireEnvironmentLock({ target: TARGET, spawnImpl });
  first.stdout.write('PIN_GLIDE_SMOKE_LOCK_ACQUIRED\n');
  const lock = await pendingFirst;
  const pendingSecond = acquireEnvironmentLock({ target: TARGET, spawnImpl });
  second.stderr.write('flock: failed to get lock\n');
  second.emit('exit', 1);
  await assert.rejects(() => pendingSecond, /holds the environment lock/);
  first.emit('exit', 0);
  await lock.release();
});

test('a timed-out lock acquisition kills the child instead of leaking its lock', async () => {
  const child = new EventEmitter();
  child.stdout = new PassThrough();
  child.stderr = new PassThrough();
  child.stdin = new PassThrough();
  let signal;
  child.kill = received => {
    signal = received;
  };
  await assert.rejects(
    () => acquireEnvironmentLock({
      target: TARGET,
      timeoutMs: 10,
      spawnImpl: () => child,
    }),
    /timed out acquiring/,
  );
  assert.equal(signal, 'SIGKILL');
  assert.equal(child.stdin.destroyed, true);
});

test('local SQL is sent through stdin and never embedded in the shell command', async () => {
  const calls = [];
  const remote = new LocalEnvironment({
    target: TARGET,
    run: async (command, args, options) => {
      calls.push({ command, args, options });
      return { command, args, code: 0, stdout: '{}', stderr: '' };
    },
  });
  const secret = 'smoke-secret-token';
  await remote.sql('SELECT 1; -- token should stay in stdin');
  assert.equal(calls.length, 1);
  assert.equal(calls[0].command, 'bash');
  assert(!calls[0].args.at(-1).includes('token should stay in stdin'));
  assert.equal(calls[0].options.input, 'SELECT 1; -- token should stay in stdin');
  assert(!secret.includes(calls[0].args.at(-1)));
});

test('release installer actions use noninteractive sudo', async () => {
  const calls = [];
  const remote = new LocalEnvironment({
    target: TARGET,
    run: async (command, args, options) => {
      calls.push({ command, args, options });
      return { stdout: '', stderr: '' };
    },
  });
  await remote.install('--prep', '1.2.3');
  assert.equal(calls[0].command, 'bash');
  assert.match(
    calls[0].args.at(-1),
    /^cd '\/srv\/pin-glide-smoke' && sudo -n env .* bash '\/srv\/pin-glide-smoke\/install\.sh' --version '1\.2\.3' --prep$/,
  );
});

test('local execution removes inherited Compose and service configuration', async () => {
  const casdoor = {
    CASDOOR_ISSUER: 'https://inherited.example.test',
    CASDOOR_ORGANIZATION: 'inherited-org',
    CASDOOR_CLIENT_ID: 'inherited-client',
    CASDOOR_CLIENT_SECRET_FILE: '/protected/inherited-client',
    CASDOOR_WEBHOOK_SECRET_FILE: '/protected/inherited-webhook',
  };
  const calls = [];
  const remote = new LocalEnvironment({
    target: TARGET,
    inheritedEnvironment: {
      PATH: '/usr/bin',
      HOME: '/home/operator',
      COMPOSE_PROJECT_NAME: 'pin-glide-dev-deadbeef',
      COMPOSE_FILE: '/tmp/other-compose.yml',
      COMPOSE_PROFILES: 'production',
      RELEASE: '9.9.9',
      PIN_GLIDE_API_BIND: '0.0.0.0',
      PIN_GLIDE_SNAPSHOT_PATH: '/mnt/share/workspace/snapshots/pin-glide',
      POSTGRES_PASSWORD: 'leaked',
      BAILIAN_API_KEY: 'leaked',
      WECHAT_APP_SECRET: 'leaked',
      QQ_APP_KEY: 'leaked',
      ...casdoor,
    },
    run: async (command, args, options) => {
      calls.push({ command, args, options });
      return { stdout: '', stderr: '' };
    },
  });
  await remote.exec('true', { env: { PIN_GLIDE_SNAPSHOT_PATH: '/tmp/override', ...casdoor } });
  await remote.exec('true');
  for (const call of calls) {
    assert.equal(call.command, 'bash');
    assert.deepEqual(call.options.env, {
      PATH: '/usr/bin',
      HOME: '/home/operator',
    });
  }
});

test('deployment environment verification rejects a non-local port or snapshot path', async () => {
  const remote = new LocalEnvironment({
    target: TARGET,
    run: async () => ({
      stdout: [
        'COMPOSE_PROJECT_NAME=pin-glide-smoke',
        'PIN_GLIDE_API_BIND=0.0.0.0',
        'PIN_GLIDE_SNAPSHOT_PATH=/mnt/share/workspace/snapshots/pin-glide',
        '',
      ].join('\n'),
      stderr: '',
    }),
  });
  await assert.rejects(() => remote.verifyDeploymentEnvironment(), /PIN_GLIDE_API_BIND=127\.0\.0\.1/);
});

test('service logs are bounded to the run window without reading the deployment environment', async () => {
  const calls = [];
  const remote = new LocalEnvironment({
    target: TARGET,
    run: async (command, args, options) => {
      calls.push({ command, args, options });
      return { stdout: '{"level":"info"}\n', stderr: '' };
    },
  });
  await remote.apiLogsSince('2026-10-21T04:00:00.000Z');
  assert.equal(calls[0].command, 'bash');
  assert.match(calls[0].args.at(-1), /logs --no-color --since/);
  assert.doesNotMatch(calls[0].args.at(-1), /--tail/);
  assert.match(calls[0].args.at(-1), /--since '2026-10-21T04:00:00\.000Z'/);
  assert.match(calls[0].args.at(-1), / api$/);
  assert.doesNotMatch(calls[0].args.at(-1), /(?:cat|sed|source).*\.env/);
});

test('the external-writer guard excludes only the snapshot dump connection', async () => {
  const remote = new LocalEnvironment({ target: TARGET, run: async () => ({ stdout: '' }) });
  let query = '';
  remote.sqlJSON = async statement => {
    query = statement;
    return { connections: 0 };
  };
  await remote.assertNoExternalWriters();
  assert.match(query, /coalesce\(application_name, ''\) <> 'pg_dump'/);
});

test('the schema audit parses the JSON object returned by PostgreSQL', async () => {
  const remote = new LocalEnvironment({
    target: TARGET,
    run: async () => ({ stdout: '', stderr: '' }),
  });
  remote.exec = async () => ({ code: 0, stdout: '{"database":"pin_glide"}\n', stderr: '' });
  assert.deepEqual(await remote.schemaAudits(), { database: 'pin_glide' });
});

test('the external-writer guard accepts no clients and rejects a remaining writer', async () => {
  const remote = new LocalEnvironment({ target: TARGET });
  remote.sqlJSON = async () => ({ connections: 0 });
  await remote.assertNoExternalWriters();
  remote.sqlJSON = async () => ({ connections: 1 });
  await assert.rejects(() => remote.assertNoExternalWriters(), /Another database writer/);
});

test('a stopped snapshot restarts the service when snapshotting fails', async () => {
  const actions = [];
  const remote = new LocalEnvironment({ target: TARGET });
  remote.install = async (action, version) => {
    actions.push(`${action}:${version}`);
    if (action === '--stop-api') return { code: 0, stdout: '', stderr: '' };
    return { code: 0, stdout: '', stderr: '' };
  };
  remote.assertNoExternalWriters = async () => {};
  remote.databaseWriteStats = async () => ({ inserted: 0, updated: 0, deleted: 0 });
  remote.listSnapshots = async () => [{ name: 'pin-glide-snapshot-20261020T030000.000000001Z-1.dump' }];
  remote.makeSnapshot = async () => {
    throw new Error('snapshot failed');
  };
  await assert.rejects(() => remote.createStoppedSnapshot('1.2.3'), /snapshot failed/);
  assert.deepEqual(actions, ['--prep:1.2.3', '--stop-api:1.2.3', '--start-api:1.2.3']);
});

test('a failed stopped snapshot removes only the archive reported by its command', async () => {
  const old = 'pin-glide-snapshot-20261020T030000.000000001Z-1.dump';
  const created = 'pin-glide-snapshot-20261020T040000.000000002Z-2.dump';
  const actions = [];
  const removed = [];
  let snapshots = 0;
  let writes = 0;
  const remote = new LocalEnvironment({ target: TARGET });
  remote.install = async (action, version) => {
    actions.push(`${action}:${version}`);
  };
  remote.assertNoExternalWriters = async () => {};
  remote.listSnapshots = async () => {
    snapshots++;
    return snapshots === 1 ? [{ name: old }] : [{ name: old }, { name: created }];
  };
  remote.databaseWriteStats = async () => (++writes === 1
    ? { inserted: 0, updated: 0, deleted: 0 }
    : { inserted: 1, updated: 0, deleted: 0 });
  remote.makeSnapshot = async () => ({ stdout: `${created}\n` });
  remote.removeSnapshot = async name => {
    removed.push(name);
  };
  await assert.rejects(() => remote.createStoppedSnapshot('1.2.3'), /Database writes occurred/);
  assert.deepEqual(removed, [created]);
  assert.deepEqual(actions, ['--prep:1.2.3', '--stop-api:1.2.3', '--start-api:1.2.3']);
});

test('a failed stopped snapshot never infers ownership from a new shared-directory archive', async () => {
  const old = 'pin-glide-snapshot-20261020T030000.000000001Z-1.dump';
  const unrelated = 'pin-glide-snapshot-20261020T040000.000000002Z-2.dump';
  const removed = [];
  let snapshots = 0;
  const remote = new LocalEnvironment({ target: TARGET });
  remote.install = async () => {};
  remote.assertNoExternalWriters = async () => {};
  remote.databaseWriteStats = async () => ({ inserted: 0, updated: 0, deleted: 0 });
  remote.listSnapshots = async () => (
    ++snapshots === 1 ? [{ name: old }] : [{ name: old }, { name: unrelated }]
  );
  remote.makeSnapshot = async () => ({ stdout: '' });
  remote.removeSnapshot = async name => {
    removed.push(name);
  };
  await assert.rejects(
    () => remote.createStoppedSnapshot('1.2.3'),
    /reported no archive/,
  );
  assert.deepEqual(removed, []);
});

test('a successful stopped snapshot returns its own archive and never infers another run', async () => {
  const old = 'pin-glide-snapshot-20261020T030000.000000001Z-1.dump';
  const created = 'pin-glide-snapshot-20261020T040000.000000002Z-2.dump';
  const actions = [];
  let snapshots = 0;
  const remote = new LocalEnvironment({ target: TARGET });
  remote.install = async (action, version) => {
    actions.push(`${action}:${version}`);
  };
  remote.assertNoExternalWriters = async () => {};
  remote.databaseWriteStats = async () => ({ inserted: 0, updated: 0, deleted: 0 });
  remote.listSnapshots = async () => (++snapshots === 1 ? [{ name: old }] : [{ name: old }, { name: created }]);
  remote.makeSnapshot = async () => ({ stdout: `${created}\n` });
  let held = false;
  assert.equal(await remote.createStoppedSnapshot('1.2.3', {
    afterStop: async () => {
      held = true;
    },
  }), created);
  assert.equal(held, true);
  assert.deepEqual(actions, ['--prep:1.2.3', '--stop-api:1.2.3', '--start-api:1.2.3']);

  const missing = new LocalEnvironment({ target: TARGET });
  missing.install = async () => {};
  missing.assertNoExternalWriters = async () => {};
  missing.databaseWriteStats = async () => ({ inserted: 0, updated: 0, deleted: 0 });
  missing.listSnapshots = async () => [{ name: old }];
  missing.makeSnapshot = async () => ({ stdout: '' });
  await assert.rejects(() => missing.createStoppedSnapshot('1.2.3'), /reported no archive/);
});

test('a held-state check failure restarts the service before snapshotting', async () => {
  const actions = [];
  const remote = new LocalEnvironment({ target: TARGET });
  remote.install = async (action, version) => {
    actions.push(`${action}:${version}`);
  };
  remote.makeSnapshot = async () => {
    throw new Error('snapshot must not run');
  };
  await assert.rejects(
    () => remote.createStoppedSnapshot('1.2.3', {
      afterStop: async () => {
        throw new Error('unknown writer state');
      },
    }),
    /unknown writer state/,
  );
  assert.deepEqual(actions, ['--prep:1.2.3', '--stop-api:1.2.3', '--start-api:1.2.3']);
});

test('the snapshot path refuses a connected writer before invoking the dump', async () => {
  const actions = [];
  const remote = new LocalEnvironment({ target: TARGET });
  remote.install = async action => {
    actions.push(action);
  };
  remote.assertNoExternalWriters = async () => {
    throw new Error('Another database writer is still connected');
  };
  remote.makeSnapshot = async () => {
    throw new Error('snapshot must not run with a writer');
  };
  await assert.rejects(
    () => remote.createStoppedSnapshot('1.2.3'),
    /Another database writer/,
  );
  assert.deepEqual(actions, ['--prep', '--stop-api', '--start-api']);
});
