import assert from 'node:assert/strict';
import test from 'node:test';

import { runModelScenarios } from './index.mjs';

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
  const request = token => ({ method: 'POST', path: '/v2/model/credentials', token });
  assert.deepEqual(requests, [
    [request('model-user_session'), 401, 'credential_invalid'],
    [request('model-uploader'), 401, 'credential_invalid'],
    [request('model-refresh'), 401, 'credential_invalid'],
    [request('model-expired-user_session'), 401, 'credential_expired'],
    [request('model-revoked-user_session'), 409, 'device_registration_revoked'],
  ]);
});
