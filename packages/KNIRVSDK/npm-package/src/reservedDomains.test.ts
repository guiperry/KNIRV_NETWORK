import * as signing from './signing.js';

// Pins every reserved domain and purpose literal. The Rust table in
// core/src/signing.rs (RESERVED_DOMAIN_PURPOSES) and the Go constants in
// go-package/signing/domains.go carry the same values; a typo in any one of them
// changes the signed bytes, so each literal is asserted by name here.
const expected: Record<string, string> = {
  CONTROLLER_DOMAIN: 'knirv.controller',
  REGISTRY_DOMAIN: 'knirv.registry',
  AUTHORITY_DOMAIN: 'knirv.authority',
  PURPOSE_BOOTNODE_ENROLL: 'bootnode-enroll',
  PURPOSE_BOND_HOLD: 'bond-hold',
  PURPOSE_BOND_RELEASE: 'bond-release',
  CHAIN_DOMAIN: 'knirv.chain',
  PURPOSE_CHAIN_CHECKPOINT: 'chain-checkpoint',
  PURPOSE_SERVICE_MESSAGE: 'service-message',
  PURPOSE_BLOCK_PROPOSER: 'block-proposer',
  PURPOSE_CHAIN_REGISTRATION: 'chain-registration',
  ORACLE_DOMAIN: 'knirv.oracle',
  PURPOSE_ORACLE_MINT: 'oracle-mint',
  PURPOSE_ORACLE_TRANSFER: 'oracle-transfer',
  PURPOSE_ORACLE_BURN: 'oracle-burn',
  PURPOSE_WALLET_REGISTRATION: 'wallet-registration',
  PURPOSE_VERIFIER_ATTESTATION: 'verifier-attestation',
  DVE_DOMAIN: 'knirv.dve',
  PURPOSE_DVE_EVIDENCE_BUNDLE: 'evidence-bundle',
  PURPOSE_DVE_VALIDATION_RESULT: 'validation-result',
  PURPOSE_DVE_ERROR_COMMIT: 'error-commit',
  PURPOSE_DVE_CAPSULE: 'capsule',
  PURPOSE_DVE_VISIT_CREDENTIAL: 'visit-credential',
  PURPOSE_DVE_LEASE_EVENT: 'lease-event',
  PURPOSE_DVE_SESSION_PAIR: 'session-pair',
  OWNER_DOMAIN: 'knirv.owner',
  PURPOSE_OWNER_CONFIRMATION: 'owner-confirmation',
};

const exported = signing as unknown as Record<string, unknown>;
for (const [name, value] of Object.entries(expected)) {
  if (exported[name] !== value) {
    throw new Error(`${name} must equal ${JSON.stringify(value)}, got ${JSON.stringify(exported[name])}`);
  }
}
console.log(`reservedDomains.test: ok (${Object.keys(expected).length} literals pinned)`);
