import {
  renderExpireAccessSQL,
  renderRevokeSenderRegistrationSQL,
} from '../credentials/fixtures.mjs';
import { runScenario } from '../harness/scenario.mjs';

const credentialsPath = '/v1/model/credentials';

function credentialRefusal(session, label, scope, status, code) {
  return session.expectProblem(
    {
      method: 'POST',
      path: credentialsPath,
      token: session.token(label, scope),
    },
    status,
    code,
  );
}

export async function runModelScenarios({ session }) {
  return runScenario(session, 'model credential authority refusals', async () => {
    const management = await credentialRefusal(session, 'model', 'user_session', 401, 'credential_invalid');
    const upload = await credentialRefusal(session, 'model', 'uploader', 401, 'credential_invalid');
    const refresh = await credentialRefusal(session, 'model', 'refresh', 401, 'credential_invalid');
    await session.remote.sql(renderExpireAccessSQL(session.plan, 'model-expired'));
    const expired = await credentialRefusal(session, 'model-expired', 'user_session', 401, 'credential_expired');
    await session.remote.sql(renderRevokeSenderRegistrationSQL(session.plan, 'model-revoked'));
    const revoked = await credentialRefusal(session, 'model-revoked', 'user_session', 409, 'device_registration_revoked');
    return { management, upload, refresh, expired, revoked };
  });
}
