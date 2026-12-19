import { runScenario } from './scenario.mjs';
import { runDeterministicTests } from './deterministic.mjs';

// The unattended journey cannot obtain a signed Casdoor browser login or fresh owner proof.
// These integration tests use provider fakes to keep the excluded business
// paths observable without labeling them as local smoke coverage.
export const excludedProviderTestReferences = Object.freeze([
  {
    test: 'TestLoginCompleteConsumesOneProofAndIsolatesSubjects',
    package: './test/integration/casdoor',
    level: 'integration',
    covers: ['casdoor-login', 'single-use-context', 'issuer-subject-mapping'],
    observes: 'one signed proof can issue one bundle and a different subject cannot inherit the Account',
  },
  {
    test: 'TestCasdoorLoginRegistersAndRestoresSenderInstallations',
    package: './test/integration/identity',
    level: 'integration',
    covers: ['casdoor-login', 'login-family-replacement', 'issuer-subject-mapping'],
    observes: 'Casdoor sign-in registers and restores a Sender and replaces its credential family',
  },
  {
    test: 'TestOwnerRevocationRequiresFreshSignedAuthentication',
    package: './test/integration/identity',
    level: 'integration',
    covers: ['device-security-revocation'],
    observes: 'device revocation requires a fresh signed Casdoor proof and conclusive Account status',
  },
  {
    test: 'TestOwnerRevocationClosesOnlyThatSenderRegistration',
    package: './test/integration/identity',
    level: 'integration',
    covers: ['device-security-revocation'],
    observes: 'an approved Sender security revocation closes one registration without disturbing shared Receiver access',
  },
  {
    test: 'TestOwnerRevocationClosesOneReceiverForEverySender',
    package: './test/integration/pairing',
    level: 'integration',
    covers: ['device-security-revocation'],
    observes: 'Receiver revocation ends its shared connection and removes every Pairing to it',
  },
  {
    test: 'TestRecoveryRequiresTheOwningSendersFreshProof',
    package: './test/integration/pairing',
    level: 'integration',
    covers: ['receiver-recovery'],
    observes: 'Receiver recovery requires the owning Sender and fresh proof of its Account',
  },
  {
    test: 'TestRecoveryReplacesTheCredentialAndPreservesRetainedAssociations',
    package: './test/integration/pairing',
    level: 'integration',
    covers: ['receiver-recovery'],
    observes: 'approved Receiver recovery replaces the credential and preserves Pairings whose keys remain available',
  },
  {
    test: 'TestRecoveryAtReceiverLimitAfterReactivation',
    package: './test/integration/pairing',
    level: 'integration',
    covers: ['account-reactivation', 'receiver-recovery'],
    observes: 'Casdoor owner proof supports Receiver recovery at capacity after Account reactivation',
  },
]);

export async function runExcludedProviderEvidence({ session, root, run } = {}) {
  return runScenario(
    session,
    'excluded real-provider paths retain separate deterministic coverage',
    async () => ({
      smokeStatus: 'excluded',
      ...(await runDeterministicTests(root, excludedProviderTestReferences, run)),
      references: excludedProviderTestReferences.map(({
        test,
        package: packagePath,
        level,
        covers,
        observes,
      }) => ({
        test,
        package: packagePath,
        level,
        covers,
        observes,
      })),
    }),
    { evidenceType: 'deterministic' },
  );
}
