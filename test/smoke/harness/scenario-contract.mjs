import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { runProcess } from '../support/commands.mjs';

const openAPI = 'generated/protocol/openapi.yaml';
const asyncAPI = 'generated/protocol/asyncapi.yaml';

export async function loadReleaseContracts(root, sourceCommit, run = runProcess) {
  if (!/^[a-f0-9]{40}$/.test(sourceCommit)) {
    throw new Error('Release contract source must be a full Git commit SHA');
  }
  try {
    const [openapi, asyncapi] = await Promise.all([
      run('git', ['show', `${sourceCommit}:${openAPI}`], { cwd: root }),
      run('git', ['show', `${sourceCommit}:${asyncAPI}`], { cwd: root }),
    ]);
    return { sourceCommit, openapiText: openapi.stdout, asyncapiText: asyncapi.stdout };
  } catch (error) {
    throw new Error(`Published contracts for ${sourceCommit} are unavailable in the local repository`, { cause: error });
  }
}

export function authPathsFromOpenAPI(document) {
  const paths = {};
  for (const [, path, operation] of document.matchAll(/^  (\/v\d+\/auth\/(refresh|logout)):\r?$/gm)) {
    if (paths[operation]) throw new Error('OpenAPI publishes multiple Sender auth versions');
    paths[operation] = path;
  }
  if (!paths.refresh || !paths.logout) throw new Error('OpenAPI is missing Sender refresh or logout');
  return paths;
}

export function modelCredentialContract(openapiText) {
  const routes = [...openapiText.matchAll(/^  (\/v([12])\/model\/credentials):\r?\n    post:\r?$/gm)];
  if (routes.length !== 1) throw new Error('OpenAPI must publish one supported model credential operation');
  const [, path, version] = routes[0];
  const receiverOnly = version === '2';
  return {
    path,
    receiverOnly,
    revokedStatus: receiverOnly ? 409 : 401,
    revokedCode: receiverOnly ? 'device_registration_revoked' : 'credential_revoked',
  };
}

export const localAuthPaths = authPathsFromOpenAPI(
  readFileSync(new URL(`../../../${openAPI}`, import.meta.url), 'utf8'),
);

// The published close meanings are the authority for what a connection must
// send, so scenarios assert against them rather than a second copy.
export function closeMeanings({ asyncapiText }) {
  return Object.fromEntries(
    [...asyncapiText.matchAll(/- code: (\d+)\s*\n\s+description: [^\n]*\n\s+reason: ?"?([^"\n]*)"?/g)]
      .map(match => [Number(match[1]), match[2]]),
  );
}

function operationIdentity(openapiText, name) {
  if (!openapiText.includes(`operationId: ${name}`)) {
    throw new Error(`Scenario names an unpublished HTTP operation ${name}`);
  }
  return { name, source: openAPI };
}

function messageIdentity(asyncapiText, name, wireName) {
  if (!wireName || !asyncapiText.includes(`name: ${wireName}`)) {
    throw new Error(`Scenario names an unpublished WSS message ${name}`);
  }
  return { name: wireName, source: asyncAPI };
}

export function contractEvidence(session, exercised, wireNames) {
  const { sourceCommit, openapiText, asyncapiText } = session.contracts;
  return {
    openapi: { source: openAPI, digest: createHash('sha256').update(openapiText).digest('hex') },
    asyncapi: { source: asyncAPI, digest: createHash('sha256').update(asyncapiText).digest('hex') },
    http: exercised.http.map(name => operationIdentity(openapiText, name)),
    wss: exercised.wss.map(name => messageIdentity(asyncapiText, name, wireNames[name])),
    sourceCommit,
  };
}
