import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

import { SmokeProblem } from '../harness/http.mjs';
import { SmokeSession } from '../harness/session.mjs';
import { runModelScenarios } from './index.mjs';

const legacyContract = `paths:
  /v1/model/credentials:
    post:
      operationId: PostModelCredentials
`;
const currentContract = readFileSync(new URL('../../../generated/protocol/openapi.yaml', import.meta.url), 'utf8');

for (const { openapiText, path, outcomes, expiredProbe } of [
  {
    openapiText: legacyContract,
    path: '/v1/model/credentials',
    outcomes: {
      'model-user_session': [401, 'credential_invalid'],
      'model-refresh': [401, 'credential_invalid'],
      'model-revoked-uploader': [401, 'credential_revoked'],
    },
    expiredProbe: false,
  },
  {
    openapiText: currentContract,
    path: '/v2/model/credentials',
    outcomes: {
      'model-user_session': [401, 'credential_invalid'],
      'model-refresh': [401, 'credential_invalid'],
      'model-uploader': [401, 'credential_invalid'],
      'model-expired-user_session': [401, 'credential_expired'],
      'model-revoked-user_session': [409, 'device_registration_revoked'],
    },
    expiredProbe: true,
  },
]) {
  test(`model smoke probes honor the contract for ${path}`, async () => {
    const plan = {
      runId: 'model-run',
      senders: [
        { id: 'sender-model-expired', label: 'model-expired', accountID: 'account-a' },
        { id: 'sender-model-revoked', label: 'model-revoked', accountID: 'account-a' },
      ],
    };
    const observed = [];
    const statements = [];
    const session = new SmokeSession({
      target: {},
      plan,
      contracts: { openapiText },
      evidence: { record() {} },
      remote: { async sql(statement) { statements.push(statement); } },
      http: {
        async call(request) {
          assert.equal(request.method, 'POST');
          assert.equal(request.path, path);
          assert.ok(Object.hasOwn(outcomes, request.token), `unexpected model probe for ${request.token}`);
          if (request.token.startsWith('model-revoked-')) {
            assert.match(statements.at(-1), /state = 'revoked'/);
          }
          observed.push(request.token);
          const [status, code] = outcomes[request.token];
          throw new SmokeProblem(status, { code });
        },
      },
    });
    session.token = (label, scope) => `${label}-${scope}`;

    const outcome = await runModelScenarios({ session });
    assert.equal(outcome.status, 'passed');
    assert.deepEqual(observed, Object.keys(outcomes));
    assert.equal(statements.length, expiredProbe ? 2 : 1);
    if (expiredProbe) assert.match(statements[0], /expires_at/);
  });
}
