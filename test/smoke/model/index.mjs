import {
  renderExpireAccessSQL,
  renderRevokeSenderRegistrationSQL,
} from '../credentials/fixtures.mjs';
import { runScenario } from '../harness/scenario.mjs';
import { modelCredentialContract } from '../harness/scenario-contract.mjs';

export async function runModelScenarios({ session }) {
  return runScenario(session, 'model credential authority refusals', async () => {
    const { path, receiverOnly, revokedStatus, revokedCode } = modelCredentialContract(session.contracts.openapiText);
    const refusal = (label, scope, status, code) => session.expectProblem(
      { method: 'POST', path, token: session.token(label, scope) }, status, code,
    );

    const management = await refusal('model', 'user_session', 401, 'credential_invalid');
    const refresh = await refusal('model', 'refresh', 401, 'credential_invalid');
    const details = { path, management, refresh };
    // Legacy upload credentials can mint live provider keys.
    if (receiverOnly) {
      details.upload = await refusal('model', 'uploader', 401, 'credential_invalid');
      await session.remote.sql(renderExpireAccessSQL(session.plan, 'model-expired'));
      details.expired = await refusal('model-expired', 'user_session', 401, 'credential_expired');
    }
    await session.remote.sql(renderRevokeSenderRegistrationSQL(session.plan, 'model-revoked'));
    details.revoked = await refusal('model-revoked', receiverOnly ? 'user_session' : 'uploader', revokedStatus, revokedCode);
    return details;
  });
}
