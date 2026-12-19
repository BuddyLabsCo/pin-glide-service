import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import test from 'node:test';

import { runModelScenarios } from './index.mjs';
import { ModelFaults } from './faults.mjs';
import {
  BailianPeer,
  BailianProblem,
  validateModelCredential,
  waitForProviderExpiry,
} from './provider.mjs';

const model = Object.freeze({
  id: 'default',
  workspaceId: 'ws-kea2u5v9va6wsdvh',
  model: 'qwen3.7-flash',
  enabled: true,
});

const responseFormat = {
  type: 'json_schema',
  json_schema: {
    name: 'otp_extraction',
    strict: true,
    schema: {
      type: 'object',
      properties: { otp: { type: ['string', 'null'] } },
      required: ['otp'],
      additionalProperties: false,
    },
  },
};

function credentialBody({ expiresAt = '2026-10-21T00:10:00Z' } = {}) {
  return {
    credential: {
      apiKey: 'st-smoke-temporary-key',
      expiresAt,
    },
    configuration: {
      provider: 'bailian',
      region: 'cn-beijing',
      baseUrl: `https://${model.workspaceId}.cn-beijing.maas.aliyuncs.com/compatible-mode/v1`,
      inference: {
        model: model.model,
        enable_thinking: false,
        response_format: structuredClone(responseFormat),
      },
    },
  };
}

test('a model credential is one enabled snapshot with the provider actual lifetime', () => {
  const issuedAt = new Date('2026-10-21T00:00:00Z');
  const issued = validateModelCredential(credentialBody(), model, issuedAt);
  assert.equal(issued.apiKey, 'st-smoke-temporary-key');
  assert.equal(issued.expiresAt, '2026-10-21T00:10:00.000Z');
  assert.equal(issued.lifetimeSeconds, 600);
  assert.deepEqual(issued.configuration, credentialBody().configuration);

  const mutations = [
    body => { body.configuration.provider = 'another-provider'; },
    body => { body.configuration.region = 'cn-hangzhou'; },
    body => { body.configuration.baseUrl = 'https://example.invalid/compatible-mode/v1'; },
    body => { body.configuration.inference.model = 'another-model'; },
    body => { body.configuration.inference.enable_thinking = true; },
    body => { body.configuration.inference.response_format.type = 'json_object'; },
    body => { body.configuration.inference.response_format.json_schema.strict = false; },
    body => {
      body.configuration.inference.response_format.json_schema.schema.properties.extra = {
        type: 'string',
      };
    },
    body => { body.configuration.inference.response_format.json_schema.schema.required = []; },
    body => { body.configuration.inference.response_format.json_schema.schema.additionalProperties = true; },
    body => { body.credential.expiresAt = '2026-10-21T00:20:00Z'; },
    body => { body.credential.expiresAt = '2026-10-20T23:59:59Z'; },
    body => { body.credential.expiresAt = '2026-10-21T08:00:00+08:00'; },
    body => { body.credential.apiKey = ''; },
    body => { body.parentKey = 'must-not-be-returned'; },
  ];
  for (const mutate of mutations) {
    const body = credentialBody();
    mutate(body);
    assert.throws(() => validateModelCredential(body, model, issuedAt));
  }
});

test('direct Bailian inference sends text only with strict nullable OTP output', async () => {
  const issued = validateModelCredential(
    credentialBody(),
    model,
    new Date('2026-10-21T00:00:00Z'),
  );
  const calls = [];
  const outputs = ['{"otp":"481927"}', '{"otp":null}'];
  const peer = new BailianPeer({
    fetchImpl: async (url, options) => {
      calls.push({ url, options, body: JSON.parse(options.body) });
      return new Response(JSON.stringify({
        id: `provider-request-${calls.length}`,
        model: 'qwen3.7-flash',
        choices: [{
          finish_reason: 'stop',
          message: { content: outputs.shift(), reasoning_content: '' },
        }],
      }), {
        status: 200,
        headers: {
          'content-type': 'application/json',
          ...(calls.length === 1 ? { 'x-request-id': 'provider-1' } : {}),
        },
      });
    },
  });

  const otpSMS = 'Pin Glide smoke: your verification code is 481927. Do not share it.';
  assert.deepEqual(
    await peer.infer({ apiKey: issued.apiKey, configuration: issued.configuration, sms: otpSMS }),
    { otp: '481927', requestId: 'provider-1', finishReason: 'stop' },
  );
  assert.deepEqual(
    await peer.infer({
      apiKey: issued.apiKey,
      configuration: issued.configuration,
      sms: 'Pin Glide smoke: this reminder contains no verification code.',
    }),
    { otp: null, requestId: 'provider-request-2', finishReason: 'stop' },
  );

  assert.equal(calls.length, 2);
  for (const call of calls) {
    assert.equal(
      call.url,
      'https://ws-kea2u5v9va6wsdvh.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/chat/completions',
    );
    assert.equal(call.options.headers.authorization, 'Bearer st-smoke-temporary-key');
    assert.equal(typeof call.body.messages[0].content, 'string');
    assert.equal(call.body.model, 'qwen3.7-flash');
    assert.equal(call.body.enable_thinking, false);
    assert.deepEqual(call.body.response_format, responseFormat);
    assert.deepEqual(Object.keys(call.body).sort(), [
      'enable_thinking',
      'messages',
      'model',
      'response_format',
    ]);
  }
  assert(calls[0].body.messages[0].content.includes(otpSMS));
});

test('Bailian inference rejects a malformed or reasoning response without exposing its body', async () => {
  const issued = validateModelCredential(
    credentialBody(),
    model,
    new Date('2026-10-21T00:00:00Z'),
  );
  for (const message of [
    { content: '{"otp":"481927","extra":true}' },
    { content: '{"otp":"481927"}', reasoning_content: 'hidden reasoning' },
  ]) {
    const peer = new BailianPeer({
      fetchImpl: async () => new Response(JSON.stringify({
        id: 'provider-bad',
        model: 'qwen3.7-flash',
        choices: [{ finish_reason: 'stop', message }],
      }), { status: 200 }),
    });
    await assert.rejects(
      () => peer.infer({
        apiKey: issued.apiKey,
        configuration: issued.configuration,
        sms: 'Your verification code is 481927.',
      }),
      error => error instanceof BailianProblem
        && !error.message.includes('481927')
        && !error.message.includes('hidden reasoning'),
    );
  }
});

test('actual expiry waits for the provider answer without changing clocks', async () => {
  let slept;
  let current = Date.parse('2026-10-21T00:09:59.000Z');
  const result = await waitForProviderExpiry('2026-10-21T00:10:00.000Z', {
    now: () => current,
    sleep: async milliseconds => {
      slept = milliseconds;
      current += milliseconds;
    },
  });
  assert.equal(slept, 3_000);
  assert.deepEqual(result, {
    expiresAt: '2026-10-21T00:10:00.000Z',
    observedAt: '2026-10-21T00:10:02.000Z',
    waitedMs: 3_000,
  });
});

test('controlled model configuration faults always restore the release row', async () => {
  const statements = [];
  const remote = {
    async sql(statement) {
      statements.push(statement);
    },
    async withInvalidBailianKey(callback) {
      return callback();
    },
    async withBailianConnectivityFault(_workspaceID, callback) {
      return callback();
    },
  };
  const faults = new ModelFaults({ remote, model });

  await assert.rejects(
    () => faults.withDisabled(async () => {
      assert.match(statements.at(-1), /enabled\s*=\s*false/);
      throw new Error('disabled configuration observed');
    }),
    /disabled configuration observed/,
  );
  assert.match(statements.at(-1), /INSERT INTO pin_glide\.model_configurations/);
  assert.match(statements.at(-1), /'ws-kea2u5v9va6wsdvh'/);
  assert.match(statements.at(-1), /'qwen3\.7-flash'/);
  assert.match(statements.at(-1), /true/);

  statements.length = 0;
  await faults.withMissing(async () => {
    assert.match(statements.at(-1), /DELETE FROM pin_glide\.model_configurations/);
  });
  assert.match(statements.at(-1), /ON CONFLICT \(id\) DO UPDATE/);

  let applied = 0;
  await faults.withInvalidParentKey(async () => {
    applied++;
  });
  await faults.withConnectivity(async () => {
    applied++;
  });
  assert.equal(applied, 2);
});

test('model configuration restoration uses the release Data Script shape', async () => {
  const script = `
import { pathToFileURL } from 'node:url';
const faults = await import(pathToFileURL(process.env.FAULTS).href);
const statements = [];
const remote = {
  async sql(statement) { statements.push(statement); },
};
const model = {
  id: 'default',
  workspaceId: 'ws-kea2u5v9va6wsdvh',
  model: 'qwen3.7-flash',
  enabled: true,
};
const fault = new faults.ModelFaults({ remote, model });
await fault.withDisabled(async () => {});
await fault.withMissing(async () => {});
process.stdout.write(JSON.stringify(statements));
`;
  const result = spawnSync('node', ['--input-type=module', '--eval', script], {
    env: {
      ...process.env,
      FAULTS: new URL('./faults.mjs', import.meta.url).pathname,
    },
    encoding: 'utf8',
  });
  assert.equal(result.status, 0, result.stderr);
  const statements = JSON.parse(result.stdout);
  assert.equal(statements.length, 4);
  for (const statement of statements.filter(value => value.includes('INSERT INTO'))) {
    assert.match(statement, /ON CONFLICT \(id\) DO UPDATE/);
    assert.match(statement, /'ws-kea2u5v9va6wsdvh'/);
    assert.match(statement, /'qwen3\.7-flash'/);
    assert.match(statement, /true/);
  }
});

test('the model smoke probe refuses Sender credentials and preserves the permanent revocation error', async () => {
  const plan = {
    runId: 'model-run',
    senders: [
      { id: 'sender-model-expired', label: 'model-expired', accountID: 'account-a' },
      { id: 'sender-model-revoked', label: 'model-revoked', accountID: 'account-a' },
    ],
  };
  const requests = [];
  const statements = [];
  const outcome = await runModelScenarios({
    session: {
      plan,
      requestIds: [],
      evidence: { record() {} },
      remote: { async sql(statement) { statements.push(statement); } },
      token: (label, scope) => `${label}-${scope}`,
      async expectProblem(request, status, code) {
        requests.push([request, status, code]);
        return { status, code };
      },
    },
  });
  assert.equal(outcome.status, 'passed');
  assert.equal(statements.length, 2);
  assert.match(statements[0], /expires_at/);
  assert.match(statements[1], /state = 'revoked'/);
  const request = token => ({ method: 'POST', path: '/v1/model/credentials', token });
  assert.deepEqual(requests, [
    [request('model-user_session'), 401, 'credential_invalid'],
    [request('model-uploader'), 401, 'credential_invalid'],
    [request('model-refresh'), 401, 'credential_invalid'],
    [request('model-expired-user_session'), 401, 'credential_expired'],
    [request('model-revoked-user_session'), 409, 'device_registration_revoked'],
  ]);
});
