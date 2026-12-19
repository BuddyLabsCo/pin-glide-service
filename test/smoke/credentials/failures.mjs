import {
  renderRevokeSenderRegistrationSQL,
  renderSupersedeFamilySQL,
} from './fixtures.mjs';
import { modelCredentialContract } from '../harness/scenario-contract.mjs';
import { durableFacts, snapshot } from '../harness/scenario.mjs';

export async function preExistingRevokedFamily(session) {
  const sender = session.sender('superseded');
  const prior = snapshot(sender);
  await session.remote.sql(renderSupersedeFamilySQL(session.plan, 'superseded'));
  sender.credentials = sender.replacementCredentials;
  session.addSecret(sender.credentials.map(item => item.token));

  const priorManagement = await session.expectProblem(
    { path: '/v1/self/receivers', token: prior.user_session.token },
    401,
    'credential_invalid',
  );
  const priorUploader = await session.expectProblem(
    {
      path: `/v1/messages/smoke-superseded-${session.plan.runId}`,
      token: prior.uploader.token,
    },
    401,
    'credential_invalid',
  );
  const priorRefresh = await session.expectProblem(
    {
      method: 'POST',
      path: session.authPaths.refresh,
      body: {
        refreshToken: prior.refresh.token,
        operationId: session.newOperationID('superseded-prior'),
        attempt: 0,
      },
    },
    401,
    'credential_revoked',
  );
  const currentOperation = session.newOperationID('superseded-current');
  const current = await session.refresh('superseded', {
    operationID: currentOperation,
    attempt: 0,
  });
  await session.verifyManagement(current.userSession.token);
  await session.verifyUploader(current.uploader.token);
  const facts = await durableFacts(session, 'superseded', [currentOperation]);
  if (facts.registrationState !== 'active' || facts.revokedCredentials < 3) {
    throw new Error('Superseded-family fixture did not revoke only the prior family');
  }

  return {
    priorManagement,
    priorUploader,
    priorRefresh,
    currentFamilyAccepted: true,
    currentOperation: { operationId: currentOperation, attempt: 0 },
    durable: {
      registrationState: facts.registrationState,
      revokedCredentials: facts.revokedCredentials,
      activeCredentials: facts.activeCredentials,
    },
  };
}
export async function permanentAndFailureOutcomes(session) {
  const { path: modelPath, revokedStatus, revokedCode } = modelCredentialContract(session.contracts.openapiText);
  await session.remote.sql(renderRevokeSenderRegistrationSQL(session.plan, 'permanent'));
  const permanent = {
    management: await session.expectProblem(
      { path: '/v1/self/receivers', token: session.token('permanent', 'user_session') },
      409,
      'device_registration_revoked',
    ),
    uploader: await session.expectProblem(
      { path: `/v1/messages/smoke-permanent-${session.plan.runId}`, token: session.token('permanent', 'uploader') },
      409,
      'device_registration_revoked',
    ),
    refresh: await session.expectProblem(
      {
        method: 'POST',
        path: session.authPaths.refresh,
        body: {
          refreshToken: session.token('permanent', 'refresh'),
          operationId: session.newOperationID('permanent-refresh'),
          attempt: 0,
        },
      },
      409,
      'device_registration_revoked',
    ),
    model: await session.expectProblem(
      { method: 'POST', path: modelPath, token: session.token('permanent', 'uploader') },
      revokedStatus,
      revokedCode,
    ),
    logout: await session.expectProblem(
      { method: 'POST', path: session.authPaths.logout, token: session.token('permanent', 'user_session') },
      409,
      'device_registration_revoked',
    ),
    switchAccount: await session.expectProblem(
      {
        method: 'POST',
        path: session.authPaths.logout,
        token: session.token('permanent', 'user_session'),
        body: { mode: 'switch_account' },
      },
      409,
      'device_registration_revoked',
    ),
  };
  const invalid = await session.expectProblem(
    { path: '/v1/self/receivers', token: 'credential-that-was-never-issued' },
    401,
    'credential_invalid',
  );
  const foreignOperation = session.newOperationID('foreign-after-permanent');
  const foreign = await session.refresh('foreign', {
    operationID: foreignOperation,
    attempt: 0,
  });
  await session.verifyManagement(foreign.userSession.token);
  await session.verifyUploader(foreign.uploader.token);
  const facts = await durableFacts(session, 'permanent');
  if (facts.registrationState !== 'revoked' || facts.activeCredentials !== 0) {
    throw new Error('Permanent registration fixture did not close every credential');
  }

  return {
    permanent,
    invalid,
    unrelatedSenderPreserved: {
      senderId: session.sender('foreign').id,
      operationId: foreignOperation,
      attempt: 0,
    },
    permanentFacts: {
      registrationState: facts.registrationState,
      activeCredentials: facts.activeCredentials,
      revokedCredentials: facts.revokedCredentials,
    },
  };
}
