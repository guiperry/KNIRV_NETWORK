/**
 * KNIRV direct-transaction and signed-message primitives.
 *
 * Every function here is a typed wrapper over the Rust core (the source of
 * truth), reached through the binding envelope in `./local.ts`. Nothing
 * cryptographic is implemented in TypeScript. See `./local.ts` for the
 * one-time initialisation contract (`initLocal`), which differs by platform.
 */
import { big, byteArray, callLocal, fromBase64, LocalCoreNotInitializedError, toBase64, type Uint64 } from './local.js';
export { initLocal, LocalCoreNotInitializedError } from './local.js';

export const KNIRV_HD_PATH = "m/44'/118'/0'/0/i";
export const ACTION_SCHEMA_VERSION = 'knirv.action.v1';
export const MESSAGE_SCHEMA_VERSION = 'knirv.message.v1';
export const ACTION_TYPE_URL = '/knirv.signing.v1.Action';
export const SECP256K1_TYPE_URL = '/cosmos.crypto.secp256k1.PubKey';
export const SIGN_MODE_DIRECT = 1;
export const RELAY_ENVELOPE_SCHEMA_VERSION = 'knirv.controller.relay-envelope.v1';
export const WASM_PUBLICATION_SCHEMA_VERSION = 'knirv.wasm_publication.v1';
export const WASM_MANIFEST_SCHEMA_VERSION = 'knirv.wasm_manifest.v1';
export const CONTROLLER_DOMAIN = 'knirv.controller';
export const SCENES_DOMAIN = 'knirv.scenes';
export const PURPOSE_SCENE_MANIFEST = 'scene-manifest';
export const ROLE_SCENE_SIGNER = 'scene-signer';
export const PURPOSE_WASM_PUBLICATION = 'wasm-publication';
export const PURPOSE_WASM_ASSIGNMENT = 'wasm-assignment';
export const PURPOSE_WASM_DOWNLOAD_GRANT = 'wasm-download-grant';
export const PURPOSE_RELAY_REQUEST = 'relay-request';
export const PURPOSE_RELAY_RESPONSE = 'relay-response';
export const RELAY_TARGET_DVE_EXPERT_ADVISOR = 'dve_expert_advisor';
export const RELAY_TARGET_CLI_SUPERVISOR = 'cli_supervisor';

// Registry / bond escrow domain and purposes (root tx-chain design rev 2).
export const REGISTRY_DOMAIN = 'knirv.registry';
export const PURPOSE_ROOT_TX_CHAIN_RECORD = 'root-tx-chain-record';
export const PURPOSE_BOND_HOLD = 'bond-hold';
export const PURPOSE_BOND_RELEASE = 'bond-release';

// Boot-node enrollment (DEC-2 / 2d.2) domain and purpose.
export const AUTHORITY_DOMAIN = 'knirv.authority';
export const PURPOSE_BOOTNODE_ENROLL = 'bootnode-enroll';

// U12 reserved chain and oracle domains. Mirrors core/src/signing.rs.
export const CHAIN_DOMAIN = 'knirv.chain';
export const PURPOSE_CHAIN_CHECKPOINT = 'chain-checkpoint';
export const PURPOSE_SERVICE_MESSAGE = 'service-message';
export const PURPOSE_BLOCK_PROPOSER = 'block-proposer';
export const PURPOSE_CHAIN_REGISTRATION = 'chain-registration';
// Resource ticket purpose under CHAIN_DOMAIN (M3). Same spelling as the Go and Rust
// constants. Not in the reserved-purpose table: the label still needs owner confirmation.
export const PURPOSE_RESOURCE_TICKET = 'resource-ticket';
// Delivery receipt purpose under CHAIN_DOMAIN (T-235 K0). Same spelling as the Go and Rust
// constants; the label still needs owner confirmation.
export const PURPOSE_DELIVERY_RECEIPT = 'delivery-receipt';
export const ORACLE_DOMAIN = 'knirv.oracle';
export const PURPOSE_ORACLE_MINT = 'oracle-mint';
export const PURPOSE_ORACLE_TRANSFER = 'oracle-transfer';
export const PURPOSE_ORACLE_BURN = 'oracle-burn';
export const PURPOSE_WALLET_REGISTRATION = 'wallet-registration';
export const PURPOSE_VERIFIER_ATTESTATION = 'verifier-attestation';

// DVE signing domain and purposes (D6A-1; DVE_Connection.md D6a step 1). Mirrors
// go-package/signing/domains.go and core/src/signing.rs.
export const DVE_DOMAIN = 'knirv.dve';
export const PURPOSE_DVE_EVIDENCE_BUNDLE = 'evidence-bundle';
export const PURPOSE_DVE_VALIDATION_RESULT = 'validation-result';
export const PURPOSE_DVE_ERROR_COMMIT = 'error-commit';
export const PURPOSE_DVE_CAPSULE = 'capsule';
export const PURPOSE_DVE_VISIT_CREDENTIAL = 'visit-credential';
export const PURPOSE_DVE_LEASE_EVENT = 'lease-event';
// Session pairing request from a scanning device (D6A-1b, Q462).
export const PURPOSE_DVE_SESSION_PAIR = 'session-pair';

// knirv.owner owner-confirmation domain (T-1009, K3; OQ-1351 A). Mirrors
// core/src/signing.rs (OWNER_DOMAIN, PURPOSE_OWNER_CONFIRMATION) and go-package/signing/domains.go.
export const OWNER_DOMAIN = 'knirv.owner';
export const PURPOSE_OWNER_CONFIRMATION = 'owner-confirmation';

// Cortex command-center signing domain (constants-only reservation; purposes gated separately).
export const CORTEX_DOMAIN = 'knirv.cortex';

// secp256k1 group order n and n/2 for the low-S rule.
const SECP256K1_N = BigInt('0xFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364141');
const SECP256K1_HALF_N = SECP256K1_N >> 1n;

/**
 * Rejects a 64-byte r||s signature whose s is above n/2 or zero (the high-S twin
 * of a valid signature is a second encoding of the same signature). The core also
 * checks this; the binding repeats it so a stale core artifact cannot accept it.
 * Other lengths are left to the core to report.
 */
export function assertLowS(signature: Uint8Array): void {
  if (signature.length !== 64) return;
  let s = 0n;
  for (const byte of signature.subarray(32)) s = (s << 8n) | BigInt(byte);
  if (s === 0n) throw new Error('signing: signature s must be non-zero');
  if (s > SECP256K1_HALF_N) throw new Error('signing: signature s must be low-S (s <= n/2)');
}

export interface BootnodeEnrollment {
  challenge: SignedMessageEnvelope;
  approval: SignedMessageEnvelope;
}

export interface RegistryRecord { chainId: string; txChainAddress: string; ownerPubKey: string; nonce: Uint64; expiresAtUnix: Uint64; }
export interface BondHold { holdId: string; operator: string; amount: string; rootRegistryId: string; expiresAtUnix: Uint64; }
export interface BondRelease { holdId: string; bootNodeChainId: string; bootNodeAddress: string; }

export type { Uint64 };
export interface KNIRVAction { schemaVersion?: string; action: string; sender: string; recipient?: string; amount?: Uint64; payload?: Uint8Array; timestampUnix: Uint64; }
export interface KNIRVFee { denom?: string; amount?: string; gasLimit?: Uint64; payer?: string; granter?: string; }
export interface DirectSignRequest { action: KNIRVAction; chainId: string; accountNumber: Uint64; sequence: Uint64; fee?: KNIRVFee; }
export interface SignedDirectTransaction { body_bytes: string; auth_info_bytes: string; signatures: string[]; public_key: string; address: string; hash: string; }
export interface MessageEnvelope { schemaVersion?: string; domain: string; purpose: string; chainId: string; nonce: string; issuedAtUnix: Uint64; expiresAtUnix: Uint64; payload: Uint8Array; }
export interface SignedMessageEnvelope { envelope: string; signature: string; public_key: string; address: string; }
export interface ParsedMessageEnvelope { schemaVersion: string; domain: string; purpose: string; chainId: string; nonce: string; issuedAtUnix: bigint; expiresAtUnix: bigint; payload: Uint8Array; }
export interface RelayEnvelope { schemaVersion?: string; requestId: string; userSubject: string; deviceId: string; dveId?: string; targetType: typeof RELAY_TARGET_DVE_EXPERT_ADVISOR | typeof RELAY_TARGET_CLI_SUPERVISOR; targetId: string; capability: string; sequence: Uint64; leaseEpoch?: Uint64; issuedAtUnix: Uint64; expiresAtUnix: Uint64; payloadDigest: string; }
export interface ParsedRelayEnvelope { schemaVersion: string; requestId: string; userSubject: string; deviceId: string; dveId: string; targetType: RelayEnvelope['targetType']; targetId: string; capability: string; sequence: bigint; leaseEpoch: bigint; issuedAtUnix: bigint; expiresAtUnix: bigint; payloadDigest: string; }
export interface CLISupervisorRelayParams { requestId: string; userSubject: string; deviceId: string; targetId: string; capability: string; sequence: Uint64; leaseEpoch: Uint64; payload: Uint8Array; ttlSeconds: number; }
export interface WasmPublicationPayload { schemaVersion?: string; networkId: string; networkFingerprint: string; artifactDigest: string; byteSize: Uint64; moduleKind: string; abiVersion?: Uint64; moduleSchemaVersion?: Uint64; buildId: string; toolchainDigest?: string; selfTestDigest?: string; publisherAddress: string; dveTemplateId?: string; }
export interface WasmManifestModule { moduleKind: string; artifactDigest: string; byteSize: Uint64; abiVersion: Uint64; moduleSchemaVersion: Uint64; capabilitiesJson: string; configurationDigest: string; downloadPath: string; publisherAddress: string; publicationStatementDigest: string; }
export interface WasmManifestPayload { schemaVersion?: string; manifestId: string; networkId: string; chainId: string; networkFingerprint: string; userSubject: string; deviceId: string; dveId?: string; leaseEpoch?: Uint64; modules: WasmManifestModule[]; relayTargetType?: string; relayTargetId?: string; assignmentId: string; assignmentVersion?: Uint64; supersedesAssignmentId?: string; }


// ---- wire mapping (camelCase public types <-> the core's snake_case JSON) ----

type Bytes64 = { bytes_base64: string };
const bytesOf = (reply: Bytes64) => fromBase64(reply.bytes_base64);

const wireAction = (a: KNIRVAction) => ({
  schema_version: a.schemaVersion, action: a.action, sender: a.sender, recipient: a.recipient, amount: a.amount,
  payload: byteArray(a.payload), timestamp_unix: a.timestampUnix,
});
const wireFee = (f?: KNIRVFee) => (f ? { denom: f.denom, amount: f.amount, gas_limit: f.gasLimit, payer: f.payer, granter: f.granter } : undefined);
/** @internal */
export const wireRequest = (r: DirectSignRequest) => ({ action: wireAction(r.action), chain_id: r.chainId, account_number: r.accountNumber, sequence: r.sequence, fee: wireFee(r.fee) });
/** @internal */
export const wireEnvelope = (e: MessageEnvelope) => ({
  schema_version: e.schemaVersion, domain: e.domain, purpose: e.purpose, chain_id: e.chainId, nonce: e.nonce,
  issued_at_unix: e.issuedAtUnix, expires_at_unix: e.expiresAtUnix, payload: byteArray(e.payload),
});
const unixSeconds = (now: Date) => Math.floor(now.getTime() / 1000);

type WireRelay = {
  schema_version?: string; request_id: string; user_subject: string; device_id: string; dve_id?: string | null;
  target_type: RelayEnvelope['targetType']; target_id: string; capability: string; sequence: number;
  lease_epoch?: number | null; issued_at_unix: number; expires_at_unix: number; payload_digest: string;
};
const wireRelay = (e: RelayEnvelope) => ({
  schema_version: e.schemaVersion, request_id: e.requestId, user_subject: e.userSubject, device_id: e.deviceId, dve_id: e.dveId,
  target_type: e.targetType, target_id: e.targetId, capability: e.capability, sequence: e.sequence, lease_epoch: e.leaseEpoch,
  issued_at_unix: e.issuedAtUnix, expires_at_unix: e.expiresAtUnix, payload_digest: e.payloadDigest,
});

export function marshalAction(action: KNIRVAction): Uint8Array {
  return bytesOf(callLocal<Bytes64>('signing.marshal_action', wireAction(action)));
}

export function buildDirectSignDoc(request: DirectSignRequest, compressedPublicKey: Uint8Array) {
  const out = callLocal<{ body_base64: string; auth_info_base64: string; sign_doc_base64: string }>('signing.build_sign_doc', {
    request: wireRequest(request), public_key_base64: toBase64(compressedPublicKey),
  });
  return { bodyBytes: fromBase64(out.body_base64), authInfoBytes: fromBase64(out.auth_info_base64), signDoc: fromBase64(out.sign_doc_base64) };
}

export const marshalTxRaw = (bodyBytes: Uint8Array, authInfoBytes: Uint8Array, signatures: Uint8Array[]): Uint8Array =>
  bytesOf(callLocal<Bytes64>('signing.marshal_tx_raw', {
    body_base64: toBase64(bodyBytes), auth_info_base64: toBase64(authInfoBytes), signatures_base64: signatures.map(toBase64),
  }));

export function publicKeyToKNIRVAddress(compressedPublicKey: Uint8Array): string {
  return callLocal<{ address: string }>('address.encode', { public_key_base64: toBase64(compressedPublicKey) }).address;
}

export async function signDirectTransaction(privateKey: Uint8Array, request: DirectSignRequest): Promise<SignedDirectTransaction> {
  return callLocal<SignedDirectTransaction>('signing.sign_direct_transaction', { private_key_base64: toBase64(privateKey), request: wireRequest(request) });
}

export function marshalMessageEnvelope(envelope: MessageEnvelope): Uint8Array {
  return bytesOf(callLocal<Bytes64>('signing.marshal_message_envelope', wireEnvelope(envelope)));
}

export async function signMessageEnvelope(privateKey: Uint8Array, envelope: MessageEnvelope): Promise<SignedMessageEnvelope> {
  return callLocal<SignedMessageEnvelope>('signing.sign_message_envelope', { private_key_base64: toBase64(privateKey), envelope: wireEnvelope(envelope) });
}

export function parseMessageEnvelope(data: Uint8Array): ParsedMessageEnvelope {
  const p = callLocal<{ schema_version: string; domain: string; purpose: string; chain_id: string; nonce: string; issued_at_unix: number; expires_at_unix: number; payload_base64: string }>(
    'signing.parse_message_envelope', { bytes_base64: toBase64(data) });
  return { schemaVersion: p.schema_version, domain: p.domain, purpose: p.purpose, chainId: p.chain_id, nonce: p.nonce, issuedAtUnix: big(p.issued_at_unix), expiresAtUnix: big(p.expires_at_unix), payload: fromBase64(p.payload_base64) };
}

export async function verifyMessage(signed: SignedMessageEnvelope, expectedDomain: string, expectedPurpose: string, expectedChainId: string, expectedNonce: string, now: Date): Promise<void> {
  assertLowS(fromBase64(signed.signature));
  callLocal('signing.verify_message', { signed, domain: expectedDomain, purpose: expectedPurpose, chain_id: expectedChainId, nonce: expectedNonce, now_unix: unixSeconds(now) });
}

// verifyMessageAtIssue verifies a signed message against its own validity window
// (evaluated at the envelope's issued-at time) for archival re-verification of
// envelopes that may now be outside their original window. Runs the
// signing.verify_message_at_issue binding in the embedded wasm (T-1009 K3).
export async function verifyMessageAtIssue(signed: SignedMessageEnvelope, expectedDomain: string, expectedPurpose: string, expectedChainId: string, expectedNonce: string): Promise<void> {
  assertLowS(fromBase64(signed.signature));
  callLocal('signing.verify_message_at_issue', { signed, domain: expectedDomain, purpose: expectedPurpose, chain_id: expectedChainId, nonce: expectedNonce });
}

export async function verifyMessagePayload(signed: SignedMessageEnvelope, expectedDomain: string, expectedPurpose: string, expectedChainId: string, expectedPayload: Uint8Array, now: Date): Promise<void> {
  assertLowS(fromBase64(signed.signature));
  callLocal('signing.verify_message_payload', { signed, domain: expectedDomain, purpose: expectedPurpose, chain_id: expectedChainId, payload_base64: toBase64(expectedPayload), now_unix: unixSeconds(now) });
}

// ---- Resource tickets (M3) ----
//
// Mirrors go-package/signing/ticket.go and core/src/signing.rs: the same canonical
// payload bytes, the same checks in the same order, the same code for each refusal.
// testvectors/signing/resource_ticket_v1.json is verified by all three.

export const RESOURCE_TICKET_SCHEMA = 'knirv.resource_ticket.v1';
/** Cap on `expires_at - issued_at`, in seconds. */
export const MAX_RESOURCE_TICKET_LIFETIME_SECONDS = 300;
/** How far ahead of the verifier's clock an issue time may be, in seconds. */
export const RESOURCE_TICKET_CLOCK_SKEW_SECONDS = 30;

/** Stable refusal codes shared with the Go errors (ErrTicket*) and the Rust
 * `ResourceTicketFailure`. Wire contract for the shared vectors; do not rename. */
export type ResourceTicketCode =
  | 'ticket_schema' | 'ticket_unsigned' | 'ticket_wrong_signer' | 'ticket_bad_signature'
  | 'ticket_no_expiry' | 'ticket_lifetime' | 'ticket_expired' | 'ticket_future' | 'ticket_epoch'
  | 'ticket_no_trust_root' | 'ticket_id' | 'ticket_max_spend';

const RESOURCE_TICKET_MESSAGES: Record<ResourceTicketCode, string> = {
  ticket_schema: 'signing: unknown resource ticket schema',
  ticket_unsigned: 'signing: resource ticket has no signature',
  ticket_wrong_signer: 'signing: resource ticket signer is not a trusted root key',
  ticket_bad_signature: 'signing: resource ticket signature does not verify over this ticket',
  ticket_no_expiry: 'signing: resource ticket has no expiry (fail closed)',
  ticket_lifetime: 'signing: resource ticket lifetime exceeds the maximum',
  ticket_expired: 'signing: resource ticket expired',
  ticket_future: 'signing: resource ticket issued in the future',
  ticket_epoch: 'signing: resource ticket root epoch is older than the accepted floor',
  ticket_no_trust_root: 'signing: no trusted root keys configured (fail closed)',
  ticket_id: 'signing: resource ticket has no unique ticket id',
  ticket_max_spend: 'signing: resource ticket max_spend_nrn is not a positive decimal of at most 20 digits',
};

/** A resource ticket was refused; `code` says which check failed. */
export class ResourceTicketError extends Error {
  constructor(public readonly code: ResourceTicketCode, detail?: string) {
    super(detail ? `${RESOURCE_TICKET_MESSAGES[code]}: ${detail}` : RESOURCE_TICKET_MESSAGES[code]);
    this.name = 'ResourceTicketError';
  }
}

/**
 * The signed payload of a resource ticket, in its transported JSON shape (the field
 * names are the wire names, so a parsed record can be passed in as it is).
 *
 * The integer fields accept a number, a bigint or a decimal string. A number must be
 * a safe integer: JSON.parse rounds anything above 2^53-1, and a rounded value would
 * not reproduce the signed bytes, so such a ticket is rejected as malformed. A caller
 * that expects larger values must parse them as bigint or string.
 */
export interface ResourceTicket {
  schema: string;
  ticket_id: string;
  resource: string;
  action: string;
  cortex_id?: string;
  grant_id?: string;
  connection_id?: string;
  holder_pubkey: string;
  audience: string;
  max_spend_nrn: Uint64;
  max_uses: Uint64;
  root_epoch: Uint64;
  issued_at: Uint64;
  expires_at: Uint64;
}

/** The transported form: the ticket and the root's signed envelope. */
export interface ResourceTicketRecord { ticket: ResourceTicket; signed: SignedMessageEnvelope; }

const U32_MAX = (1n << 32n) - 1n;
const U64_MAX = (1n << 64n) - 1n;
const I64_MIN = -(1n << 63n);
const I64_MAX = (1n << 63n) - 1n;

function ticketInteger(value: unknown, field: string, min: bigint, max: bigint): bigint {
  let out: bigint;
  if (value === undefined || value === null) out = 0n; // Go leaves a missing field at zero
  else if (typeof value === 'bigint') out = value;
  else if (typeof value === 'number') {
    if (!Number.isSafeInteger(value)) throw new Error(`signing: resource ticket ${field} is not an exact integer`);
    out = BigInt(value);
  } else if (typeof value === 'string' && /^-?(0|[1-9][0-9]*)$/.test(value)) out = BigInt(value);
  else throw new Error(`signing: resource ticket ${field} is not an integer`);
  if (out < min || out > max) throw new Error(`signing: resource ticket ${field} is out of range`);
  return out;
}

function ticketText(value: unknown, field: string): string {
  if (value === undefined || value === null) return ''; // Go leaves a missing field empty
  if (typeof value !== 'string') throw new Error(`signing: resource ticket ${field} is not a string`);
  return value;
}

/** `value` as a JSON string exactly as Go's encoding/json writes it: `"` and `\`
 * escaped, `\b \f \n \r \t` short forms, other control characters as `\u00xx`, and
 * `<`, `>`, `&`, U+2028, U+2029 as `\uXXXX` (lower-case hex). JSON.stringify leaves
 * that last set unescaped, so it cannot be used for bytes a Go signer produced. A
 * lone surrogate becomes U+FFFD, as it does when Go decodes it. */
function goJsonString(value: string): string {
  let out = '"';
  for (let i = 0; i < value.length; i++) {
    const c = value.charCodeAt(i);
    if (c === 0x22) out += '\\"';
    else if (c === 0x5c) out += '\\\\';
    else if (c === 0x08) out += '\\b';
    else if (c === 0x0c) out += '\\f';
    else if (c === 0x0a) out += '\\n';
    else if (c === 0x0d) out += '\\r';
    else if (c === 0x09) out += '\\t';
    else if (c < 0x20 || c === 0x3c || c === 0x3e || c === 0x26 || c === 0x2028 || c === 0x2029) {
      out += '\\u' + c.toString(16).padStart(4, '0');
    } else if (c >= 0xd800 && c <= 0xdfff) {
      const next = i + 1 < value.length ? value.charCodeAt(i + 1) : 0;
      if (c <= 0xdbff && next >= 0xdc00 && next <= 0xdfff) {
        out += value[i] + value[i + 1];
        i++;
      } else {
        out += '�';
      }
    } else {
      out += value[i];
    }
  }
  return out + '"';
}

type TicketFields = {
  schema: string; ticketId: string; resource: string; action: string; cortexId: string; grantId: string;
  connectionId: string; holderPubkey: string; audience: string; maxSpendNrn: bigint; maxUses: bigint;
  rootEpoch: bigint; issuedAt: bigint; expiresAt: bigint;
};

function ticketFields(t: ResourceTicket): TicketFields {
  if (t === null || typeof t !== 'object') throw new Error('signing: resource ticket is not an object');
  return {
    schema: ticketText(t.schema, 'schema'), ticketId: ticketText(t.ticket_id, 'ticket_id'),
    resource: ticketText(t.resource, 'resource'), action: ticketText(t.action, 'action'),
    cortexId: ticketText(t.cortex_id, 'cortex_id'), grantId: ticketText(t.grant_id, 'grant_id'),
    connectionId: ticketText(t.connection_id, 'connection_id'),
    holderPubkey: ticketText(t.holder_pubkey, 'holder_pubkey'), audience: ticketText(t.audience, 'audience'),
    maxSpendNrn: ticketInteger(t.max_spend_nrn, 'max_spend_nrn', 0n, U64_MAX),
    maxUses: ticketInteger(t.max_uses, 'max_uses', 0n, U32_MAX),
    rootEpoch: ticketInteger(t.root_epoch, 'root_epoch', 0n, U64_MAX),
    issuedAt: ticketInteger(t.issued_at, 'issued_at', I64_MIN, I64_MAX),
    expiresAt: ticketInteger(t.expires_at, 'expires_at', I64_MIN, I64_MAX),
  };
}

function canonicalTicketFields(f: TicketFields): Uint8Array {
  const members = [
    `"schema":${goJsonString(f.schema)}`, `"ticket_id":${goJsonString(f.ticketId)}`,
    `"resource":${goJsonString(f.resource)}`, `"action":${goJsonString(f.action)}`,
  ];
  if (f.cortexId !== '') members.push(`"cortex_id":${goJsonString(f.cortexId)}`);
  if (f.grantId !== '') members.push(`"grant_id":${goJsonString(f.grantId)}`);
  if (f.connectionId !== '') members.push(`"connection_id":${goJsonString(f.connectionId)}`);
  members.push(
    `"holder_pubkey":${goJsonString(f.holderPubkey)}`, `"audience":${goJsonString(f.audience)}`,
    `"max_spend_nrn":${f.maxSpendNrn}`, `"max_uses":${f.maxUses}`, `"root_epoch":${f.rootEpoch}`,
    `"issued_at":${f.issuedAt}`, `"expires_at":${f.expiresAt}`,
  );
  return new TextEncoder().encode(`{${members.join(',')}}`);
}

/** The bytes the root signs for `ticket`: Go's json.Marshal of its ResourceTicket
 * struct (fixed field order; cortex_id, grant_id and connection_id left out when
 * empty; Go string escaping). Throws a plain Error when a field is malformed. */
export function canonicalResourceTicket(ticket: ResourceTicket): Uint8Array {
  return canonicalTicketFields(ticketFields(ticket));
}

function checkTicketWindow(f: Pick<TicketFields, 'issuedAt' | 'expiresAt'>, nowUnix: bigint, skewSeconds: bigint): void {
  if (nowUnix >= f.expiresAt) throw new ResourceTicketError('ticket_expired');
  if (f.issuedAt > nowUnix + skewSeconds) throw new ResourceTicketError('ticket_future');
}

/** The time check: refuses a ticket that is expired at `now` (the expiry second
 * itself is expired) or that claims an issue time more than `skewSeconds` ahead. */
export function checkResourceTicketWindow(ticket: ResourceTicket, now: Date, skewSeconds: number = RESOURCE_TICKET_CLOCK_SKEW_SECONDS): void {
  checkTicketWindow(ticketFields(ticket), BigInt(unixSeconds(now)), BigInt(skewSeconds));
}

const sameBytes = (a: Uint8Array, b: Uint8Array) => a.length === b.length && a.every((byte, i) => byte === b[i]);

/**
 * Checks a record against the trusted root keys (compressed secp256k1 public keys
 * from trusted configuration) and throws a ResourceTicketError naming the failed
 * check. Fail closed, in this order: non-empty trust set, schema, ticket id,
 * signature present, signer in the trust set, expiry present, lifetime cap, root
 * epoch at or above `minEpoch`, not expired, not issued in the future, and the
 * envelope signature over exactly the canonical bytes of this ticket.
 *
 * Like the Go verifier it does not check single use, the requested resource, action
 * or audience, or the connection binding: those fields are signed here and compared
 * with the live request by the caller.
 *
 * A ticket whose fields have the wrong JSON type or an inexact integer throws a
 * plain Error (Go fails to decode such a record before any ticket check runs).
 */
export async function verifyResourceTicket(record: ResourceTicketRecord, trustedRoots: Uint8Array[], chainId: string, minEpoch: Uint64, now: Date): Promise<void> {
  if (!trustedRoots || trustedRoots.length === 0) throw new ResourceTicketError('ticket_no_trust_root');
  if (record === null || typeof record !== 'object') throw new Error('signing: resource ticket record is not an object');
  const f = ticketFields(record.ticket);
  if (f.schema !== RESOURCE_TICKET_SCHEMA) throw new ResourceTicketError('ticket_schema');
  if (f.ticketId === '') throw new ResourceTicketError('ticket_id');
  const signed = record.signed;
  if (!signed || !signed.signature || !signed.envelope) throw new ResourceTicketError('ticket_unsigned');
  let publicKey: Uint8Array | undefined;
  try {
    publicKey = fromBase64(String(signed.public_key ?? ''));
  } catch {
    publicKey = undefined;
  }
  const signer = publicKey;
  if (!signer || !trustedRoots.some((root) => root.length > 0 && sameBytes(root, signer))) {
    throw new ResourceTicketError('ticket_wrong_signer');
  }
  if (f.expiresAt === 0n) throw new ResourceTicketError('ticket_no_expiry');
  if (f.expiresAt <= f.issuedAt) throw new ResourceTicketError('ticket_expired');
  if (f.expiresAt - f.issuedAt > BigInt(MAX_RESOURCE_TICKET_LIFETIME_SECONDS)) throw new ResourceTicketError('ticket_lifetime');
  if (f.rootEpoch < big(minEpoch)) throw new ResourceTicketError('ticket_epoch');
  checkTicketWindow(f, BigInt(unixSeconds(now)), BigInt(RESOURCE_TICKET_CLOCK_SKEW_SECONDS));
  try {
    await verifyMessagePayload(signed, CHAIN_DOMAIN, PURPOSE_RESOURCE_TICKET, chainId, canonicalTicketFields(f), now);
  } catch (error) {
    // An uninitialised core is a host set-up fault, not a verdict on the ticket.
    if (error instanceof LocalCoreNotInitializedError) throw error;
    throw new ResourceTicketError('ticket_bad_signature', error instanceof Error ? error.message : String(error));
  }
}

/** verifyResourceTicket as a verdict: a refusal is returned with its stable code
 * instead of thrown. Malformed input and an uninitialised core still throw. */
export async function verifyResourceTicketDetail(
  record: ResourceTicketRecord, trustedRoots: Uint8Array[], chainId: string, minEpoch: Uint64, now: Date,
): Promise<{ valid: true } | { valid: false; code: ResourceTicketCode; message: string }> {
  try {
    await verifyResourceTicket(record, trustedRoots, chainId, minEpoch, now);
    return { valid: true };
  } catch (error) {
    if (error instanceof ResourceTicketError) return { valid: false, code: error.code, message: error.message };
    throw error;
  }
}

// ---- Resource tickets v2 (T-5, OQ-28 A) ----
//
// Schema knirv.resource_ticket.v2 carries max_spend_nrn as a decimal string (1 to 20
// ASCII digits, no leading zero, never zero), so the limit is not capped at 2^64-1.
// v1 is unchanged: v1 records keep verifying until their own expires_at. Mirrors
// go-package/signing/ticket_v2.go and core/src/signing.rs. The vectors in
// testvectors/signing/resource_ticket_v2.json are verified by all three.

export const RESOURCE_TICKET_SCHEMA_V2 = 'knirv.resource_ticket.v2';
/** Longest accepted decimal form of v2 `max_spend_nrn`. */
export const RESOURCE_TICKET_MAX_SPEND_DIGITS = 20;

/**
 * The v2 signed payload, in its transported JSON shape. Same fields as
 * `ResourceTicket`, except `max_spend_nrn` is a decimal string, not an integer.
 */
export interface ResourceTicketV2 {
  schema: string;
  ticket_id: string;
  resource: string;
  action: string;
  cortex_id?: string;
  grant_id?: string;
  connection_id?: string;
  holder_pubkey: string;
  audience: string;
  max_spend_nrn: string;
  max_uses: Uint64;
  root_epoch: Uint64;
  issued_at: Uint64;
  expires_at: Uint64;
}

/** The transported v2 form: the ticket and the root's signed envelope. */
export interface ResourceTicketRecordV2 { ticket: ResourceTicketV2; signed: SignedMessageEnvelope; }

/** True when `value` is 1 to 20 ASCII digits with no leading zero (zero is refused). */
export function validMaxSpendNrn(value: string): boolean {
  return /^[1-9][0-9]{0,19}$/.test(value);
}

type TicketFieldsV2 = Omit<TicketFields, 'maxSpendNrn'> & { maxSpendNrn: string };

function ticketFieldsV2(t: ResourceTicketV2): TicketFieldsV2 {
  if (t === null || typeof t !== 'object') throw new Error('signing: resource ticket is not an object');
  // Integer and text fields share the v1 checks; max_spend_nrn is read as text here.
  const { maxSpendNrn: _unused, ...rest } = ticketFields({ ...t, max_spend_nrn: 0 } as unknown as ResourceTicket);
  return { ...rest, maxSpendNrn: ticketText(t.max_spend_nrn, 'max_spend_nrn') };
}

function canonicalTicketFieldsV2(f: TicketFieldsV2): Uint8Array {
  const members = [
    `"schema":${goJsonString(f.schema)}`, `"ticket_id":${goJsonString(f.ticketId)}`,
    `"resource":${goJsonString(f.resource)}`, `"action":${goJsonString(f.action)}`,
  ];
  if (f.cortexId !== '') members.push(`"cortex_id":${goJsonString(f.cortexId)}`);
  if (f.grantId !== '') members.push(`"grant_id":${goJsonString(f.grantId)}`);
  if (f.connectionId !== '') members.push(`"connection_id":${goJsonString(f.connectionId)}`);
  members.push(
    `"holder_pubkey":${goJsonString(f.holderPubkey)}`, `"audience":${goJsonString(f.audience)}`,
    `"max_spend_nrn":${goJsonString(f.maxSpendNrn)}`, `"max_uses":${f.maxUses}`, `"root_epoch":${f.rootEpoch}`,
    `"issued_at":${f.issuedAt}`, `"expires_at":${f.expiresAt}`,
  );
  return new TextEncoder().encode(`{${members.join(',')}}`);
}

/** The bytes the root signs for a v2 `ticket` (Go: json.Marshal of ResourceTicketV2). */
export function canonicalResourceTicketV2(ticket: ResourceTicketV2): Uint8Array {
  return canonicalTicketFieldsV2(ticketFieldsV2(ticket));
}

/**
 * Verifies a v2 record against the trusted root keys and throws a ResourceTicketError
 * naming the failed check. Fail closed, in this order: non-empty trust set, schema,
 * ticket id, signature present, signer in the trust set, max_spend_nrn format, expiry
 * present, lifetime cap, root epoch at or above `minEpoch`, not expired, not issued in
 * the future, and the envelope signature over the canonical bytes of this ticket.
 */
export async function verifyResourceTicketV2(record: ResourceTicketRecordV2, trustedRoots: Uint8Array[], chainId: string, minEpoch: Uint64, now: Date): Promise<void> {
  if (!trustedRoots || trustedRoots.length === 0) throw new ResourceTicketError('ticket_no_trust_root');
  if (record === null || typeof record !== 'object') throw new Error('signing: resource ticket record is not an object');
  const f = ticketFieldsV2(record.ticket);
  if (f.schema !== RESOURCE_TICKET_SCHEMA_V2) throw new ResourceTicketError('ticket_schema');
  if (f.ticketId === '') throw new ResourceTicketError('ticket_id');
  const signed = record.signed;
  if (!signed || !signed.signature || !signed.envelope) throw new ResourceTicketError('ticket_unsigned');
  let publicKey: Uint8Array | undefined;
  try {
    publicKey = fromBase64(String(signed.public_key ?? ''));
  } catch {
    publicKey = undefined;
  }
  if (!publicKey || !trustedRoots.some((root) => root.length > 0 && sameBytes(root, publicKey))) {
    throw new ResourceTicketError('ticket_wrong_signer');
  }
  if (!validMaxSpendNrn(f.maxSpendNrn)) throw new ResourceTicketError('ticket_max_spend');
  if (f.expiresAt === 0n) throw new ResourceTicketError('ticket_no_expiry');
  if (f.expiresAt <= f.issuedAt) throw new ResourceTicketError('ticket_expired');
  if (f.expiresAt - f.issuedAt > BigInt(MAX_RESOURCE_TICKET_LIFETIME_SECONDS)) throw new ResourceTicketError('ticket_lifetime');
  if (f.rootEpoch < big(minEpoch)) throw new ResourceTicketError('ticket_epoch');
  checkTicketWindow(f, BigInt(unixSeconds(now)), BigInt(RESOURCE_TICKET_CLOCK_SKEW_SECONDS));
  try {
    await verifyMessagePayload(signed, CHAIN_DOMAIN, PURPOSE_RESOURCE_TICKET, chainId, canonicalTicketFieldsV2(f), now);
  } catch (error) {
    // An uninitialised core is a host set-up fault, not a verdict on the ticket.
    if (error instanceof LocalCoreNotInitializedError) throw error;
    throw new ResourceTicketError('ticket_bad_signature', error instanceof Error ? error.message : String(error));
  }
}

/** verifyResourceTicketV2 as a verdict: a refusal comes back with its stable code. */
export async function verifyResourceTicketV2Detail(
  record: ResourceTicketRecordV2, trustedRoots: Uint8Array[], chainId: string, minEpoch: Uint64, now: Date,
): Promise<{ valid: true } | { valid: false; code: ResourceTicketCode; message: string }> {
  try {
    await verifyResourceTicketV2(record, trustedRoots, chainId, minEpoch, now);
    return { valid: true };
  } catch (error) {
    if (error instanceof ResourceTicketError) return { valid: false, code: error.code, message: error.message };
    throw error;
  }
}

// ---- Delivery receipts (T-235 K0) ----
//
// Mirrors go-package/signing/receipt.go and core/src/signing.rs: the same canonical
// payload bytes, the same checks in the same order, the same code for each refusal.
// testvectors/signing/delivery_receipt_v1.json is verified by all three.

export const DELIVERY_RECEIPT_SCHEMA = 'knirv.delivery_receipt.v1';
/** How long after `delivered_at` the receipt envelope stays valid, in seconds. */
export const MAX_DELIVERY_RECEIPT_AGE_SECONDS = 24 * 60 * 60;
/** Cap on the `amount_base_units` decimal string. */
export const MAX_RECEIPT_AMOUNT_DIGITS = 78;
/** How far ahead of the verifier's clock a delivery time may be, in seconds. */
export const DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS = 30;

/** Stable refusal codes shared with the Go errors (ErrReceipt*) and the Rust
 * `DeliveryReceiptFailure`. Wire contract for the shared vectors; do not rename. */
export type DeliveryReceiptCode =
  | 'receipt_schema' | 'receipt_no_provider' | 'receipt_unsigned' | 'receipt_id' | 'receipt_fields'
  | 'receipt_amount' | 'receipt_wrong_provider' | 'receipt_future' | 'receipt_expired' | 'receipt_bad_signature';

const DELIVERY_RECEIPT_MESSAGES: Record<DeliveryReceiptCode, string> = {
  receipt_schema: 'signing: unknown delivery receipt schema',
  receipt_no_provider: 'signing: no expected provider key supplied (fail closed)',
  receipt_unsigned: 'signing: delivery receipt has no signature',
  receipt_id: 'signing: delivery receipt has no valid receipt id',
  receipt_fields: 'signing: delivery receipt is missing a required field',
  receipt_amount: 'signing: delivery receipt amount is not a canonical decimal string',
  receipt_wrong_provider: 'signing: delivery receipt signer is not the expected provider key',
  receipt_future: 'signing: delivery receipt delivery time is in the future',
  receipt_expired: 'signing: delivery receipt is older than the maximum age',
  receipt_bad_signature: 'signing: delivery receipt signature does not verify over this receipt',
};

/** A delivery receipt was refused; `code` says which check failed. */
export class DeliveryReceiptError extends Error {
  constructor(public readonly code: DeliveryReceiptCode, detail?: string) {
    super(detail ? `${DELIVERY_RECEIPT_MESSAGES[code]}: ${detail}` : DELIVERY_RECEIPT_MESSAGES[code]);
    this.name = 'DeliveryReceiptError';
  }
}

/** The signed payload of a delivery receipt, in its transported JSON shape (the field
 * names are the wire names). `delivered_at` accepts a safe-integer number, a bigint or
 * a decimal string; `amount_base_units` is always a decimal string. */
export interface DeliveryReceipt {
  schema: string;
  receipt_id: string;
  ticket_id: string;
  connection_id: string;
  resource: string;
  action: string;
  call_id: string;
  amount_base_units: string;
  delivered_at: Uint64;
  provider: string;
}

/** The transported form: the receipt and the provider's signed envelope. */
export interface DeliveryReceiptRecord { receipt: DeliveryReceipt; signed: SignedMessageEnvelope; }

type ReceiptFields = {
  schema: string; receiptId: string; ticketId: string; connectionId: string; resource: string; action: string;
  callId: string; amount: string; deliveredAt: bigint; provider: string;
};

function receiptText(value: unknown, field: string): string {
  if (value === undefined || value === null) return ''; // Go leaves a missing field empty
  if (typeof value !== 'string') throw new Error(`signing: delivery receipt ${field} is not a string`);
  return value;
}

function receiptDeliveredAt(value: unknown): bigint {
  let out: bigint;
  if (value === undefined || value === null) out = 0n; // Go leaves a missing field at zero
  else if (typeof value === 'bigint') out = value;
  else if (typeof value === 'number') {
    if (!Number.isSafeInteger(value)) throw new Error('signing: delivery receipt delivered_at is not an exact integer');
    out = BigInt(value);
  } else if (typeof value === 'string' && /^-?(0|[1-9][0-9]*)$/.test(value)) out = BigInt(value);
  else throw new Error('signing: delivery receipt delivered_at is not an integer');
  if (out < I64_MIN || out > I64_MAX) throw new Error('signing: delivery receipt delivered_at is out of range');
  return out;
}

function receiptFields(r: DeliveryReceipt): ReceiptFields {
  if (r === null || typeof r !== 'object') throw new Error('signing: delivery receipt is not an object');
  return {
    schema: receiptText(r.schema, 'schema'), receiptId: receiptText(r.receipt_id, 'receipt_id'),
    ticketId: receiptText(r.ticket_id, 'ticket_id'), connectionId: receiptText(r.connection_id, 'connection_id'),
    resource: receiptText(r.resource, 'resource'), action: receiptText(r.action, 'action'),
    callId: receiptText(r.call_id, 'call_id'), amount: receiptText(r.amount_base_units, 'amount_base_units'),
    deliveredAt: receiptDeliveredAt(r.delivered_at), provider: receiptText(r.provider, 'provider'),
  };
}

function canonicalReceiptFields(f: ReceiptFields): Uint8Array {
  const members = [
    `"schema":${goJsonString(f.schema)}`, `"receipt_id":${goJsonString(f.receiptId)}`,
    `"ticket_id":${goJsonString(f.ticketId)}`, `"connection_id":${goJsonString(f.connectionId)}`,
    `"resource":${goJsonString(f.resource)}`, `"action":${goJsonString(f.action)}`,
    `"call_id":${goJsonString(f.callId)}`, `"amount_base_units":${goJsonString(f.amount)}`,
    `"delivered_at":${f.deliveredAt}`, `"provider":${goJsonString(f.provider)}`,
  ];
  return new TextEncoder().encode(`{${members.join(',')}}`);
}

/** The bytes the provider signs for `receipt`: Go's json.Marshal of its DeliveryReceipt
 * struct (fixed field order, no omitted members, Go string escaping). Throws a plain
 * Error when a field is malformed. */
export function canonicalDeliveryReceipt(receipt: DeliveryReceipt): Uint8Array {
  return canonicalReceiptFields(receiptFields(receipt));
}

/** ASCII digits only, 1..78 long, no leading zero unless the value is exactly "0". */
function canonicalReceiptAmount(amount: string): boolean {
  if (amount.length === 0 || amount.length > MAX_RECEIPT_AMOUNT_DIGITS) return false;
  if (!/^[0-9]+$/.test(amount)) return false;
  return amount === '0' || amount[0] !== '0';
}

function checkReceiptShape(f: ReceiptFields): void {
  if (f.schema !== DELIVERY_RECEIPT_SCHEMA) throw new DeliveryReceiptError('receipt_schema');
  // The Go cap counts bytes, not UTF-16 units.
  const idBytes = new TextEncoder().encode(f.receiptId).length;
  if (f.receiptId === '' || idBytes > 128 || /[ \t\r\n]/.test(f.receiptId)) throw new DeliveryReceiptError('receipt_id');
  if (f.ticketId === '' || f.connectionId === '' || f.resource === '' || f.action === '' || f.callId === ''
    || f.provider === '' || f.deliveredAt <= 0n) throw new DeliveryReceiptError('receipt_fields');
  if (!canonicalReceiptAmount(f.amount)) throw new DeliveryReceiptError('receipt_amount');
}

function checkReceiptWindow(f: ReceiptFields, nowUnix: bigint, skewSeconds: bigint): void {
  if (f.deliveredAt > nowUnix + skewSeconds) throw new DeliveryReceiptError('receipt_future');
  if (nowUnix >= f.deliveredAt + BigInt(MAX_DELIVERY_RECEIPT_AGE_SECONDS)) throw new DeliveryReceiptError('receipt_expired');
}

/** The time check: refuses a delivery time more than `skewSeconds` ahead of `now`, or a
 * receipt at or past the maximum age. */
export function checkDeliveryReceiptWindow(receipt: DeliveryReceipt, now: Date, skewSeconds: number = DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS): void {
  checkReceiptWindow(receiptFields(receipt), BigInt(unixSeconds(now)), BigInt(skewSeconds));
}

const bytesToHex = (bytes: Uint8Array) => Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');

/**
 * Checks a record against the provider key the caller trusts for this resource
 * (`expectedProvider`, a compressed secp256k1 public key from the resource directory or a
 * static allow-list) and throws a DeliveryReceiptError naming the failed check. Fail
 * closed, in this order: schema, expected key present, signature present, receipt shape,
 * signer == expectedProvider == receipt.provider, delivery time not in the future, receipt
 * not older than the maximum age, and the envelope signature over exactly the canonical
 * bytes of this receipt. The provider key is never taken from the receipt.
 *
 * A receipt whose fields have the wrong JSON type or an inexact integer throws a plain
 * Error (Go fails to decode such a record before any receipt check runs).
 */
export async function verifyDeliveryReceipt(record: DeliveryReceiptRecord, expectedProvider: Uint8Array, chainId: string, now: Date): Promise<void> {
  if (record === null || typeof record !== 'object') throw new Error('signing: delivery receipt record is not an object');
  const f = receiptFields(record.receipt);
  if (f.schema !== DELIVERY_RECEIPT_SCHEMA) throw new DeliveryReceiptError('receipt_schema');
  if (!expectedProvider || expectedProvider.length === 0) throw new DeliveryReceiptError('receipt_no_provider');
  const signed = record.signed;
  if (!signed || !signed.signature || !signed.envelope) throw new DeliveryReceiptError('receipt_unsigned');
  checkReceiptShape(f);
  let signer: Uint8Array | undefined;
  try {
    signer = fromBase64(String(signed.public_key ?? ''));
  } catch {
    signer = undefined;
  }
  if (!signer || !sameBytes(signer, expectedProvider) || f.provider !== bytesToHex(expectedProvider)) {
    throw new DeliveryReceiptError('receipt_wrong_provider');
  }
  checkReceiptWindow(f, BigInt(unixSeconds(now)), BigInt(DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS));
  try {
    await verifyMessagePayload(signed, CHAIN_DOMAIN, PURPOSE_DELIVERY_RECEIPT, chainId, canonicalReceiptFields(f), now);
  } catch (error) {
    // An uninitialised core is a host set-up fault, not a verdict on the receipt.
    if (error instanceof LocalCoreNotInitializedError) throw error;
    throw new DeliveryReceiptError('receipt_bad_signature', error instanceof Error ? error.message : String(error));
  }
}

/** verifyDeliveryReceipt as a verdict: a refusal is returned with its stable code
 * instead of thrown. Malformed input and an uninitialised core still throw. */
export async function verifyDeliveryReceiptDetail(
  record: DeliveryReceiptRecord, expectedProvider: Uint8Array, chainId: string, now: Date,
): Promise<{ valid: true } | { valid: false; code: DeliveryReceiptCode; message: string }> {
  try {
    await verifyDeliveryReceipt(record, expectedProvider, chainId, now);
    return { valid: true };
  } catch (error) {
    if (error instanceof DeliveryReceiptError) return { valid: false, code: error.code, message: error.message };
    throw error;
  }
}

// ---- Root tx-chain registry record signing (CRITICAL: unauthenticated POST /register) ----

const wireRegistryRecord = (r: RegistryRecord) => ({
  chain_id: r.chainId, tx_chain_address: r.txChainAddress, owner_pub_key: r.ownerPubKey,
  nonce: r.nonce, expires_at_unix: r.expiresAtUnix,
});
const wireBondHold = (h: BondHold) => ({
  hold_id: h.holdId, operator: h.operator, amount: h.amount,
  root_registry_id: h.rootRegistryId, expires_at_unix: h.expiresAtUnix,
});
const wireBondRelease = (r: BondRelease) => ({
  hold_id: r.holdId, boot_node_chain_id: r.bootNodeChainId, boot_node_address: r.bootNodeAddress,
});

/** Signs a root-tx-chain registry record (secp256k1 via the Rust core). */
export async function signRegistryRecord(privateKey: Uint8Array, chainId: string, record: RegistryRecord, issuedAtUnix: number): Promise<SignedMessageEnvelope> {
  return callLocal<SignedMessageEnvelope>('signing.sign_registry_record', {
    private_key_base64: toBase64(privateKey), chain_id: chainId, record: wireRegistryRecord(record), issued_at_unix: issuedAtUnix,
  });
}

/**
 * Verifies a signed root-tx-chain registry record. `expectedRootAddress` and
 * `expectedRootRegistryId` are the trusted root identity / immutable root registry
 * id and MUST come from configuration — never from the request or record.
 */
export async function verifyRegistryRecord(signed: SignedMessageEnvelope, expectedRootAddress: string, expectedRootRegistryId: string, now: Date): Promise<RegistryRecord> {
  const out = callLocal<{ valid: boolean; record: RegistryRecord }>('signing.verify_registry_record', {
    signed, expected_root_address: expectedRootAddress, expected_root_registry_id: expectedRootRegistryId, now_unix: unixSeconds(now),
  });
  return out.record;
}

/** Signs a bond-hold request bound to the root registry id. */
export async function signBondHold(privateKey: Uint8Array, rootRegistryId: string, hold: BondHold, issuedAtUnix: number): Promise<SignedMessageEnvelope> {
  return callLocal<SignedMessageEnvelope>('signing.sign_bond_hold', {
    private_key_base64: toBase64(privateKey), root_registry_id: rootRegistryId, hold: wireBondHold(hold), issued_at_unix: issuedAtUnix,
  });
}

/** Verifies a bond-hold request. */
export async function verifyBondHold(signed: SignedMessageEnvelope, expectedRootRegistryId: string, now: Date): Promise<BondHold> {
  const out = callLocal<{ valid: boolean; hold: BondHold }>('signing.verify_bond_hold', {
    signed, root_registry_id: expectedRootRegistryId, now_unix: unixSeconds(now),
  });
  return out.hold;
}

/** Signs a bond-release request bound to the boot node chain id. */
export async function signBondRelease(privateKey: Uint8Array, bootNodeChainId: string, release: BondRelease, issuedAtUnix: number): Promise<SignedMessageEnvelope> {
  return callLocal<SignedMessageEnvelope>('signing.sign_bond_release', {
    private_key_base64: toBase64(privateKey), boot_node_chain_id: bootNodeChainId, release: wireBondRelease(release), issued_at_unix: issuedAtUnix,
  });
}

/** Verifies a bond-release request. */
export async function verifyBondRelease(signed: SignedMessageEnvelope, expectedBootNodeChainId: string, now: Date): Promise<BondRelease> {
  const out = callLocal<{ valid: boolean; release: BondRelease }>('signing.verify_bond_release', {
    signed, boot_node_chain_id: expectedBootNodeChainId, now_unix: unixSeconds(now),
  });
  return out.release;
}

/** Signs the new boot-node key's enrollment challenge, binding the operator claim into the
 * signed payload (operator-to-key binding, DEC-2). Thin pass-through to the Rust core. */
export async function signBootnodeEnrollChallenge(
  privateKey: Uint8Array, chainId: string, nonce: string,
  issuedAtUnix: number, expiresAtUnix: number, operator: string, claims: Uint8Array,
): Promise<SignedMessageEnvelope> {
  return callLocal<SignedMessageEnvelope>('signing.sign_bootnode_enroll_challenge', {
    private_key_base64: toBase64(privateKey), chain_id: chainId, nonce,
    issued_at_unix: issuedAtUnix, expires_at_unix: expiresAtUnix, operator,
    claims: toBase64(claims),
  });
}

/** Signs the root owner's approval of a challenge. The approval covers the challenge's base64
 * envelope AND the boot-node public key (`bootPublicKey`, base64, the challenge signer's key),
 * so it cannot be moved onto a challenge re-signed under another key. Thin pass-through to the
 * Rust core. */
export async function signBootnodeEnrollApproval(
  rootKey: Uint8Array, chainId: string, nonce: string,
  issuedAtUnix: number, expiresAtUnix: number, challengeEnvelope: string, bootPublicKey: string,
): Promise<SignedMessageEnvelope> {
  return callLocal<SignedMessageEnvelope>('signing.sign_bootnode_enroll_approval', {
    private_key_base64: toBase64(rootKey), chain_id: chainId, nonce,
    issued_at_unix: issuedAtUnix, expires_at_unix: expiresAtUnix, challenge_envelope: challengeEnvelope,
    boot_public_key: bootPublicKey,
  });
}

/** Stable enrollment refusal codes returned by the Rust core (BootnodeEnrollFailure). Wire
 * contract, mirrored verbatim from the Go binding; do not rename. */
export type BootnodeEnrollCode =
  | 'challenge_encoding' | 'challenge_malformed' | 'challenge_domain' | 'challenge_window'
  | 'challenge_public_key' | 'challenge_address' | 'challenge_signature' | 'operator_mismatch'
  | 'approval_untrusted_root' | 'approval_encoding' | 'approval_malformed' | 'approval_domain'
  | 'approval_window' | 'approval_public_key' | 'approval_address' | 'approval_signature'
  | 'approval_payload_mismatch';

/** Verifies an approved enrollment without consuming its nonce. On rejection, `code` is the
 * core's stable reason code. A valid result carries the nonce the host must consume. */
export async function verifyBootnodeEnrollmentDetail(
  enrollment: BootnodeEnrollment, expectedRootPublicKey: string, expectedOperator: string, now: Date,
): Promise<{ valid: true; nonce: string } | { valid: false; code: BootnodeEnrollCode; message: string }> {
  const out = await callLocal<{ valid: boolean; nonce: string; code?: BootnodeEnrollCode; message?: string }>(
    'signing.verify_bootnode_enrollment', {
      enrollment, expected_root_public_key: expectedRootPublicKey, expected_operator: expectedOperator,
      now_unix: unixSeconds(now),
    });
  if (out.valid) return { valid: true, nonce: out.nonce };
  return { valid: false, code: out.code as BootnodeEnrollCode, message: out.message ?? '' };
}

/** Verifies an approved enrollment, enforcing operator match and replay prevention. Cryptographic
 * verification is delegated to the Rust core, which authenticates the full approval→challenge→root
 * binding and returns the consumed nonce. The host then durably consumes that nonce through its own
 * atomic NonceStore: a replay (already consumed) yields false even though the crypto check passed.
 * Thin pass-through to the Rust core. */
export async function verifyBootnodeEnrollment(
  enrollment: BootnodeEnrollment, expectedRootPublicKey: string, expectedOperator: string,
  store: import('./nonceStore.js').NonceStore, now: Date,
): Promise<boolean> {
  const verdict = await verifyBootnodeEnrollmentDetail(enrollment, expectedRootPublicKey, expectedOperator, now);
  if (!verdict.valid) return false;
  return store.consume(verdict.nonce);
}

/** True when `signed` is exactly the canonical encoding of `expected` with a valid signature. */
export async function verifyMessageEnvelope(signed: SignedMessageEnvelope, expected: MessageEnvelope): Promise<boolean> {
  try {
    const canonical = marshalMessageEnvelope(expected);
    const received = fromBase64(signed.envelope);
    if (canonical.length !== received.length || canonical.some((byte, index) => byte !== received[index])) return false;
    assertLowS(fromBase64(signed.signature));
    // The envelope bytes are identical, so checking at its own issue time
    // exercises the signature and address without a wall-clock dependency.
    callLocal('signing.verify_message', {
      signed, domain: expected.domain, purpose: expected.purpose, chain_id: expected.chainId, nonce: expected.nonce,
      now_unix: BigInt(expected.issuedAtUnix),
    });
    return true;
  } catch {
    return false;
  }
}

export function marshalRelayEnvelope(envelope: RelayEnvelope): Uint8Array {
  return bytesOf(callLocal<Bytes64>('relay.marshal', wireRelay(envelope)));
}

export function parseRelayEnvelope(data: Uint8Array): ParsedRelayEnvelope {
  const e = callLocal<WireRelay>('relay.parse', { bytes_base64: toBase64(data) });
  return {
    schemaVersion: e.schema_version ?? '', requestId: e.request_id, userSubject: e.user_subject, deviceId: e.device_id, dveId: e.dve_id ?? '',
    targetType: e.target_type, targetId: e.target_id, capability: e.capability, sequence: big(e.sequence), leaseEpoch: big(e.lease_epoch),
    issuedAtUnix: big(e.issued_at_unix), expiresAtUnix: big(e.expires_at_unix), payloadDigest: e.payload_digest,
  };
}

/** Creates a CLI-supervisor relay envelope with a SHA-256 payload binding. */
export function newCLISupervisorRelay(params: CLISupervisorRelayParams): RelayEnvelope {
  if (!Number.isSafeInteger(params.ttlSeconds)) throw new Error('ttlSeconds must be a safe integer');
  const e = callLocal<WireRelay>('relay.new_cli_supervisor', {
    request_id: params.requestId, user_subject: params.userSubject, device_id: params.deviceId, target_id: params.targetId,
    capability: params.capability, sequence: params.sequence, lease_epoch: params.leaseEpoch, payload: byteArray(params.payload),
    ttl_seconds: params.ttlSeconds, issued_at_unix: Math.floor(Date.now() / 1000),
  });
  return {
    schemaVersion: e.schema_version, requestId: e.request_id, userSubject: e.user_subject, deviceId: e.device_id,
    ...(e.dve_id ? { dveId: e.dve_id } : {}), targetType: e.target_type, targetId: e.target_id, capability: e.capability,
    sequence: e.sequence, leaseEpoch: e.lease_epoch ?? 0, issuedAtUnix: e.issued_at_unix, expiresAtUnix: e.expires_at_unix,
    payloadDigest: e.payload_digest,
  };
}

/** Signs the canonical relay-response message derived from a relay envelope. */
export async function signCLISupervisorRelayResponse(privateKey: Uint8Array, envelope: RelayEnvelope, chainId: string): Promise<SignedMessageEnvelope> {
  return callLocal<SignedMessageEnvelope>('relay.sign_cli_supervisor_response', { private_key_base64: toBase64(privateKey), envelope: wireRelay(envelope), chain_id: chainId });
}

const wirePublication = (p: WasmPublicationPayload) => ({
  schema_version: p.schemaVersion, network_id: p.networkId, network_fingerprint: p.networkFingerprint, artifact_digest: p.artifactDigest,
  byte_size: p.byteSize, module_kind: p.moduleKind, abi_version: p.abiVersion, module_schema_version: p.moduleSchemaVersion,
  build_id: p.buildId, toolchain_digest: p.toolchainDigest, self_test_digest: p.selfTestDigest, publisher_address: p.publisherAddress,
  dve_template_id: p.dveTemplateId,
});

export function marshalWasmPublicationPayload(payload: WasmPublicationPayload): Uint8Array {
  return bytesOf(callLocal<Bytes64>('wasm.publication.marshal', wirePublication(payload)));
}

type WireModule = {
  module_kind: string; artifact_digest: string; byte_size: number; abi_version: number; module_schema_version: number;
  capabilities_json: string; configuration_digest: string; download_path: string; publisher_address: string; publication_statement_digest: string;
};
type WireManifest = {
  schema_version: string; manifest_id: string; network_id: string; chain_id: string; network_fingerprint: string; user_subject: string;
  device_id: string; dve_id: string; lease_epoch: number; modules: WireModule[]; relay_target_type: string; relay_target_id: string;
  assignment_id: string; assignment_version: number; supersedes_assignment_id: string;
};

export function marshalWasmManifestPayload(p: WasmManifestPayload): Uint8Array {
  return bytesOf(callLocal<Bytes64>('wasm.assignment.marshal', {
    schema_version: p.schemaVersion, manifest_id: p.manifestId, network_id: p.networkId, chain_id: p.chainId,
    network_fingerprint: p.networkFingerprint, user_subject: p.userSubject, device_id: p.deviceId, dve_id: p.dveId,
    lease_epoch: p.leaseEpoch, relay_target_type: p.relayTargetType, relay_target_id: p.relayTargetId,
    assignment_id: p.assignmentId, assignment_version: p.assignmentVersion, supersedes_assignment_id: p.supersedesAssignmentId,
    modules: p.modules.map((m) => ({
      module_kind: m.moduleKind, artifact_digest: m.artifactDigest, byte_size: m.byteSize, abi_version: m.abiVersion,
      module_schema_version: m.moduleSchemaVersion, capabilities_json: m.capabilitiesJson, configuration_digest: m.configurationDigest,
      download_path: m.downloadPath, publisher_address: m.publisherAddress, publication_statement_digest: m.publicationStatementDigest,
    })),
  }));
}

export function parseWasmManifestPayload(data: Uint8Array): WasmManifestPayload {
  const p = callLocal<WireManifest>('wasm.assignment.parse', { bytes_base64: toBase64(data) });
  return {
    schemaVersion: p.schema_version, manifestId: p.manifest_id, networkId: p.network_id, chainId: p.chain_id,
    networkFingerprint: p.network_fingerprint, userSubject: p.user_subject, deviceId: p.device_id, dveId: p.dve_id,
    leaseEpoch: big(p.lease_epoch), relayTargetType: p.relay_target_type, relayTargetId: p.relay_target_id,
    assignmentId: p.assignment_id, assignmentVersion: big(p.assignment_version), supersedesAssignmentId: p.supersedes_assignment_id,
    modules: p.modules.map((m) => ({
      moduleKind: m.module_kind, artifactDigest: m.artifact_digest, byteSize: big(m.byte_size), abiVersion: big(m.abi_version),
      moduleSchemaVersion: big(m.module_schema_version), capabilitiesJson: m.capabilities_json, configurationDigest: m.configuration_digest,
      downloadPath: m.download_path, publisherAddress: m.publisher_address, publicationStatementDigest: m.publication_statement_digest,
    })),
  };
}

// ---- Raw (registry-compatible compact) signing contract -----------------------
//
// The raw compact endpoint signs a precomputed 32-byte digest with a named
// identity and returns a hex 64-byte r||s secp256k1 signature (the leading
// recovery byte is stripped) — byte-identical to the registry's legacy dcrd
// SignCompact(priv, digest, true)[1:]. The canonical contract lives in the Rust
// core (core/src/secrets.rs RAW_SIGN_*); this is the generated TypeScript binding
// mirror so the purpose allowlist and 32-byte digest rule cannot drift, and the
// OpenBao plugin enforces the same contract server-side as the outer gate
// (OpenBao.md §4.6).

export const RAW_SIGN_ALLOWED_PURPOSES = ['failover-identity'] as const;

export interface RawSignRequest {
  purpose: string;
  /** Hex-encoded 32-byte sha256 digest. The caller canonicalizes; the signer never re-canonicalizes. */
  digestHex: string;
}

export interface RawSignResponse {
  /** Hex 64-byte r||s secp256k1 compact signature (recovery byte stripped). */
  signatureHex: string;
}

/** Throws when `request` violates the canonical raw-sign contract. */
export function validateRawSign(request: RawSignRequest): void {
  const purpose = request.purpose.trim();
  if (!(RAW_SIGN_ALLOWED_PURPOSES as readonly string[]).includes(purpose)) {
    throw new Error(
      `raw signing not permitted for purpose ${JSON.stringify(request.purpose)}; allowed: ${JSON.stringify(RAW_SIGN_ALLOWED_PURPOSES)}`,
    );
  }
  const digest = hexToBytes(request.digestHex.trim());
  if (digest.length !== 32) {
    throw new Error(`raw sign requires a 32-byte digest, got ${digest.length}`);
  }
}

function hexToBytes(s: string): Uint8Array {
  const clean = s.replace(/^0x/i, '');
  if (clean.length % 2 !== 0 || !/^[0-9a-fA-F]*$/.test(clean)) {
    throw new Error('raw sign digest must be hex');
  }
  const out = new Uint8Array(clean.length / 2);
  for (let i = 0; i < out.length; i++) out[i] = parseInt(clean.substr(i * 2, 2), 16);
  return out;
}

/** Independent known-answer vector (core/src/secrets.rs raw_sign_kat). Frozen once:
 * private key 1 → the secp256k1 generator point G. The OpenBao plugin signs with
 * dcrd and must reproduce `sig64Hex` for `digestHex` exactly, proving the 64-byte
 * r||s compact format is byte-identical to legacy dcrd SignCompact(..., true)[1:]. */
export const RAW_SIGN_KAT = {
  privHex: '0000000000000000000000000000000000000000000000000000000000000001',
  digestHex: '27a63df12ab9b1c25967ac3a371c19b65d6f326fcd0748b2b3f657bfd0e64e22',
  compactHex: '20031002a1c9f5e00ac84199972dc2c02dec4580d703d9f572d0fcbd960d33c53e10055df6e29204b5c780de6f0cf6a3ed9e4f017150c04feab3423f43cf2074e4',
  sig64Hex: '031002a1c9f5e00ac84199972dc2c02dec4580d703d9f572d0fcbd960d33c53e10055df6e29204b5c780de6f0cf6a3ed9e4f017150c04feab3423f43cf2074e4',
  pubHex: '0279be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798',
  recoveryByte: 0x20,
};
