/**
 * KNIRV direct-transaction and signed-message primitives.
 *
 * Every function here is a typed wrapper over the Rust core (the source of
 * truth), reached through the binding envelope in `./local.ts`. Nothing
 * cryptographic is implemented in TypeScript. See `./local.ts` for the
 * one-time initialisation contract (`initLocal`), which differs by platform.
 */
import { type Uint64 } from './local.js';
export { initLocal, LocalCoreNotInitializedError } from './local.js';
export declare const KNIRV_HD_PATH = "m/44'/118'/0'/0/i";
export declare const ACTION_SCHEMA_VERSION = "knirv.action.v1";
export declare const MESSAGE_SCHEMA_VERSION = "knirv.message.v1";
export declare const ACTION_TYPE_URL = "/knirv.signing.v1.Action";
export declare const SECP256K1_TYPE_URL = "/cosmos.crypto.secp256k1.PubKey";
export declare const SIGN_MODE_DIRECT = 1;
export declare const RELAY_ENVELOPE_SCHEMA_VERSION = "knirv.controller.relay-envelope.v1";
export declare const WASM_PUBLICATION_SCHEMA_VERSION = "knirv.wasm_publication.v1";
export declare const WASM_MANIFEST_SCHEMA_VERSION = "knirv.wasm_manifest.v1";
export declare const CONTROLLER_DOMAIN = "knirv.controller";
export declare const SCENES_DOMAIN = "knirv.scenes";
export declare const PURPOSE_SCENE_MANIFEST = "scene-manifest";
export declare const ROLE_SCENE_SIGNER = "scene-signer";
export declare const PURPOSE_WASM_PUBLICATION = "wasm-publication";
export declare const PURPOSE_WASM_ASSIGNMENT = "wasm-assignment";
export declare const PURPOSE_WASM_DOWNLOAD_GRANT = "wasm-download-grant";
export declare const PURPOSE_RELAY_REQUEST = "relay-request";
export declare const PURPOSE_RELAY_RESPONSE = "relay-response";
export declare const RELAY_TARGET_DVE_EXPERT_ADVISOR = "dve_expert_advisor";
export declare const RELAY_TARGET_CLI_SUPERVISOR = "cli_supervisor";
export declare const REGISTRY_DOMAIN = "knirv.registry";
export declare const PURPOSE_ROOT_TX_CHAIN_RECORD = "root-tx-chain-record";
export declare const PURPOSE_BOND_HOLD = "bond-hold";
export declare const PURPOSE_BOND_RELEASE = "bond-release";
export declare const AUTHORITY_DOMAIN = "knirv.authority";
export declare const PURPOSE_BOOTNODE_ENROLL = "bootnode-enroll";
export declare const CHAIN_DOMAIN = "knirv.chain";
export declare const PURPOSE_CHAIN_CHECKPOINT = "chain-checkpoint";
export declare const PURPOSE_SERVICE_MESSAGE = "service-message";
export declare const PURPOSE_BLOCK_PROPOSER = "block-proposer";
export declare const PURPOSE_CHAIN_REGISTRATION = "chain-registration";
export declare const PURPOSE_RESOURCE_TICKET = "resource-ticket";
export declare const PURPOSE_DELIVERY_RECEIPT = "delivery-receipt";
export declare const ORACLE_DOMAIN = "knirv.oracle";
export declare const PURPOSE_ORACLE_MINT = "oracle-mint";
export declare const PURPOSE_ORACLE_TRANSFER = "oracle-transfer";
export declare const PURPOSE_ORACLE_BURN = "oracle-burn";
export declare const PURPOSE_WALLET_REGISTRATION = "wallet-registration";
export declare const PURPOSE_VERIFIER_ATTESTATION = "verifier-attestation";
export declare const DVE_DOMAIN = "knirv.dve";
export declare const PURPOSE_DVE_EVIDENCE_BUNDLE = "evidence-bundle";
export declare const PURPOSE_DVE_VALIDATION_RESULT = "validation-result";
export declare const PURPOSE_DVE_ERROR_COMMIT = "error-commit";
export declare const PURPOSE_DVE_CAPSULE = "capsule";
export declare const PURPOSE_DVE_VISIT_CREDENTIAL = "visit-credential";
export declare const PURPOSE_DVE_LEASE_EVENT = "lease-event";
export declare const PURPOSE_DVE_SESSION_PAIR = "session-pair";
export declare const CORTEX_DOMAIN = "knirv.cortex";
/**
 * Rejects a 64-byte r||s signature whose s is above n/2 or zero (the high-S twin
 * of a valid signature is a second encoding of the same signature). The core also
 * checks this; the binding repeats it so a stale core artifact cannot accept it.
 * Other lengths are left to the core to report.
 */
export declare function assertLowS(signature: Uint8Array): void;
export interface BootnodeEnrollment {
    challenge: SignedMessageEnvelope;
    approval: SignedMessageEnvelope;
}
export interface RegistryRecord {
    chainId: string;
    txChainAddress: string;
    ownerPubKey: string;
    nonce: Uint64;
    expiresAtUnix: Uint64;
}
export interface BondHold {
    holdId: string;
    operator: string;
    amount: string;
    rootRegistryId: string;
    expiresAtUnix: Uint64;
}
export interface BondRelease {
    holdId: string;
    bootNodeChainId: string;
    bootNodeAddress: string;
}
export type { Uint64 };
export interface KNIRVAction {
    schemaVersion?: string;
    action: string;
    sender: string;
    recipient?: string;
    amount?: Uint64;
    payload?: Uint8Array;
    timestampUnix: Uint64;
}
export interface KNIRVFee {
    denom?: string;
    amount?: string;
    gasLimit?: Uint64;
    payer?: string;
    granter?: string;
}
export interface DirectSignRequest {
    action: KNIRVAction;
    chainId: string;
    accountNumber: Uint64;
    sequence: Uint64;
    fee?: KNIRVFee;
}
export interface SignedDirectTransaction {
    body_bytes: string;
    auth_info_bytes: string;
    signatures: string[];
    public_key: string;
    address: string;
    hash: string;
}
export interface MessageEnvelope {
    schemaVersion?: string;
    domain: string;
    purpose: string;
    chainId: string;
    nonce: string;
    issuedAtUnix: Uint64;
    expiresAtUnix: Uint64;
    payload: Uint8Array;
}
export interface SignedMessageEnvelope {
    envelope: string;
    signature: string;
    public_key: string;
    address: string;
}
export interface ParsedMessageEnvelope {
    schemaVersion: string;
    domain: string;
    purpose: string;
    chainId: string;
    nonce: string;
    issuedAtUnix: bigint;
    expiresAtUnix: bigint;
    payload: Uint8Array;
}
export interface RelayEnvelope {
    schemaVersion?: string;
    requestId: string;
    userSubject: string;
    deviceId: string;
    dveId?: string;
    targetType: typeof RELAY_TARGET_DVE_EXPERT_ADVISOR | typeof RELAY_TARGET_CLI_SUPERVISOR;
    targetId: string;
    capability: string;
    sequence: Uint64;
    leaseEpoch?: Uint64;
    issuedAtUnix: Uint64;
    expiresAtUnix: Uint64;
    payloadDigest: string;
}
export interface ParsedRelayEnvelope {
    schemaVersion: string;
    requestId: string;
    userSubject: string;
    deviceId: string;
    dveId: string;
    targetType: RelayEnvelope['targetType'];
    targetId: string;
    capability: string;
    sequence: bigint;
    leaseEpoch: bigint;
    issuedAtUnix: bigint;
    expiresAtUnix: bigint;
    payloadDigest: string;
}
export interface CLISupervisorRelayParams {
    requestId: string;
    userSubject: string;
    deviceId: string;
    targetId: string;
    capability: string;
    sequence: Uint64;
    leaseEpoch: Uint64;
    payload: Uint8Array;
    ttlSeconds: number;
}
export interface WasmPublicationPayload {
    schemaVersion?: string;
    networkId: string;
    networkFingerprint: string;
    artifactDigest: string;
    byteSize: Uint64;
    moduleKind: string;
    abiVersion?: Uint64;
    moduleSchemaVersion?: Uint64;
    buildId: string;
    toolchainDigest?: string;
    selfTestDigest?: string;
    publisherAddress: string;
    dveTemplateId?: string;
}
export interface WasmManifestModule {
    moduleKind: string;
    artifactDigest: string;
    byteSize: Uint64;
    abiVersion: Uint64;
    moduleSchemaVersion: Uint64;
    capabilitiesJson: string;
    configurationDigest: string;
    downloadPath: string;
    publisherAddress: string;
    publicationStatementDigest: string;
}
export interface WasmManifestPayload {
    schemaVersion?: string;
    manifestId: string;
    networkId: string;
    chainId: string;
    networkFingerprint: string;
    userSubject: string;
    deviceId: string;
    dveId?: string;
    leaseEpoch?: Uint64;
    modules: WasmManifestModule[];
    relayTargetType?: string;
    relayTargetId?: string;
    assignmentId: string;
    assignmentVersion?: Uint64;
    supersedesAssignmentId?: string;
}
/** @internal */
export declare const wireRequest: (r: DirectSignRequest) => {
    action: {
        schema_version: string | undefined;
        action: string;
        sender: string;
        recipient: string | undefined;
        amount: Uint64 | undefined;
        payload: number[] | undefined;
        timestamp_unix: Uint64;
    };
    chain_id: string;
    account_number: Uint64;
    sequence: Uint64;
    fee: {
        denom: string | undefined;
        amount: string | undefined;
        gas_limit: Uint64 | undefined;
        payer: string | undefined;
        granter: string | undefined;
    } | undefined;
};
/** @internal */
export declare const wireEnvelope: (e: MessageEnvelope) => {
    schema_version: string | undefined;
    domain: string;
    purpose: string;
    chain_id: string;
    nonce: string;
    issued_at_unix: Uint64;
    expires_at_unix: Uint64;
    payload: number[] | undefined;
};
export declare function marshalAction(action: KNIRVAction): Uint8Array;
export declare function buildDirectSignDoc(request: DirectSignRequest, compressedPublicKey: Uint8Array): {
    bodyBytes: Uint8Array<ArrayBufferLike>;
    authInfoBytes: Uint8Array<ArrayBufferLike>;
    signDoc: Uint8Array<ArrayBufferLike>;
};
export declare const marshalTxRaw: (bodyBytes: Uint8Array, authInfoBytes: Uint8Array, signatures: Uint8Array[]) => Uint8Array;
export declare function publicKeyToKNIRVAddress(compressedPublicKey: Uint8Array): string;
export declare function signDirectTransaction(privateKey: Uint8Array, request: DirectSignRequest): Promise<SignedDirectTransaction>;
export declare function marshalMessageEnvelope(envelope: MessageEnvelope): Uint8Array;
export declare function signMessageEnvelope(privateKey: Uint8Array, envelope: MessageEnvelope): Promise<SignedMessageEnvelope>;
export declare function parseMessageEnvelope(data: Uint8Array): ParsedMessageEnvelope;
export declare function verifyMessage(signed: SignedMessageEnvelope, expectedDomain: string, expectedPurpose: string, expectedChainId: string, expectedNonce: string, now: Date): Promise<void>;
export declare function verifyMessageAtIssue(signed: SignedMessageEnvelope, expectedDomain: string, expectedPurpose: string, expectedChainId: string, expectedNonce: string): Promise<void>;
export declare function verifyMessagePayload(signed: SignedMessageEnvelope, expectedDomain: string, expectedPurpose: string, expectedChainId: string, expectedPayload: Uint8Array, now: Date): Promise<void>;
export declare const RESOURCE_TICKET_SCHEMA = "knirv.resource_ticket.v1";
/** Cap on `expires_at - issued_at`, in seconds. */
export declare const MAX_RESOURCE_TICKET_LIFETIME_SECONDS = 300;
/** How far ahead of the verifier's clock an issue time may be, in seconds. */
export declare const RESOURCE_TICKET_CLOCK_SKEW_SECONDS = 30;
/** Stable refusal codes shared with the Go errors (ErrTicket*) and the Rust
 * `ResourceTicketFailure`. Wire contract for the shared vectors; do not rename. */
export type ResourceTicketCode = 'ticket_schema' | 'ticket_unsigned' | 'ticket_wrong_signer' | 'ticket_bad_signature' | 'ticket_no_expiry' | 'ticket_lifetime' | 'ticket_expired' | 'ticket_future' | 'ticket_epoch' | 'ticket_no_trust_root' | 'ticket_id' | 'ticket_max_spend';
/** A resource ticket was refused; `code` says which check failed. */
export declare class ResourceTicketError extends Error {
    readonly code: ResourceTicketCode;
    constructor(code: ResourceTicketCode, detail?: string);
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
export interface ResourceTicketRecord {
    ticket: ResourceTicket;
    signed: SignedMessageEnvelope;
}
/** The bytes the root signs for `ticket`: Go's json.Marshal of its ResourceTicket
 * struct (fixed field order; cortex_id, grant_id and connection_id left out when
 * empty; Go string escaping). Throws a plain Error when a field is malformed. */
export declare function canonicalResourceTicket(ticket: ResourceTicket): Uint8Array;
/** The time check: refuses a ticket that is expired at `now` (the expiry second
 * itself is expired) or that claims an issue time more than `skewSeconds` ahead. */
export declare function checkResourceTicketWindow(ticket: ResourceTicket, now: Date, skewSeconds?: number): void;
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
export declare function verifyResourceTicket(record: ResourceTicketRecord, trustedRoots: Uint8Array[], chainId: string, minEpoch: Uint64, now: Date): Promise<void>;
/** verifyResourceTicket as a verdict: a refusal is returned with its stable code
 * instead of thrown. Malformed input and an uninitialised core still throw. */
export declare function verifyResourceTicketDetail(record: ResourceTicketRecord, trustedRoots: Uint8Array[], chainId: string, minEpoch: Uint64, now: Date): Promise<{
    valid: true;
} | {
    valid: false;
    code: ResourceTicketCode;
    message: string;
}>;
export declare const RESOURCE_TICKET_SCHEMA_V2 = "knirv.resource_ticket.v2";
/** Longest accepted decimal form of v2 `max_spend_nrn`. */
export declare const RESOURCE_TICKET_MAX_SPEND_DIGITS = 20;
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
export interface ResourceTicketRecordV2 {
    ticket: ResourceTicketV2;
    signed: SignedMessageEnvelope;
}
/** True when `value` is 1 to 20 ASCII digits with no leading zero (zero is refused). */
export declare function validMaxSpendNrn(value: string): boolean;
/** The bytes the root signs for a v2 `ticket` (Go: json.Marshal of ResourceTicketV2). */
export declare function canonicalResourceTicketV2(ticket: ResourceTicketV2): Uint8Array;
/**
 * Verifies a v2 record against the trusted root keys and throws a ResourceTicketError
 * naming the failed check. Fail closed, in this order: non-empty trust set, schema,
 * ticket id, signature present, signer in the trust set, max_spend_nrn format, expiry
 * present, lifetime cap, root epoch at or above `minEpoch`, not expired, not issued in
 * the future, and the envelope signature over the canonical bytes of this ticket.
 */
export declare function verifyResourceTicketV2(record: ResourceTicketRecordV2, trustedRoots: Uint8Array[], chainId: string, minEpoch: Uint64, now: Date): Promise<void>;
/** verifyResourceTicketV2 as a verdict: a refusal comes back with its stable code. */
export declare function verifyResourceTicketV2Detail(record: ResourceTicketRecordV2, trustedRoots: Uint8Array[], chainId: string, minEpoch: Uint64, now: Date): Promise<{
    valid: true;
} | {
    valid: false;
    code: ResourceTicketCode;
    message: string;
}>;
export declare const DELIVERY_RECEIPT_SCHEMA = "knirv.delivery_receipt.v1";
/** How long after `delivered_at` the receipt envelope stays valid, in seconds. */
export declare const MAX_DELIVERY_RECEIPT_AGE_SECONDS: number;
/** Cap on the `amount_base_units` decimal string. */
export declare const MAX_RECEIPT_AMOUNT_DIGITS = 78;
/** How far ahead of the verifier's clock a delivery time may be, in seconds. */
export declare const DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS = 30;
/** Stable refusal codes shared with the Go errors (ErrReceipt*) and the Rust
 * `DeliveryReceiptFailure`. Wire contract for the shared vectors; do not rename. */
export type DeliveryReceiptCode = 'receipt_schema' | 'receipt_no_provider' | 'receipt_unsigned' | 'receipt_id' | 'receipt_fields' | 'receipt_amount' | 'receipt_wrong_provider' | 'receipt_future' | 'receipt_expired' | 'receipt_bad_signature';
/** A delivery receipt was refused; `code` says which check failed. */
export declare class DeliveryReceiptError extends Error {
    readonly code: DeliveryReceiptCode;
    constructor(code: DeliveryReceiptCode, detail?: string);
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
export interface DeliveryReceiptRecord {
    receipt: DeliveryReceipt;
    signed: SignedMessageEnvelope;
}
/** The bytes the provider signs for `receipt`: Go's json.Marshal of its DeliveryReceipt
 * struct (fixed field order, no omitted members, Go string escaping). Throws a plain
 * Error when a field is malformed. */
export declare function canonicalDeliveryReceipt(receipt: DeliveryReceipt): Uint8Array;
/** The time check: refuses a delivery time more than `skewSeconds` ahead of `now`, or a
 * receipt at or past the maximum age. */
export declare function checkDeliveryReceiptWindow(receipt: DeliveryReceipt, now: Date, skewSeconds?: number): void;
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
export declare function verifyDeliveryReceipt(record: DeliveryReceiptRecord, expectedProvider: Uint8Array, chainId: string, now: Date): Promise<void>;
/** verifyDeliveryReceipt as a verdict: a refusal is returned with its stable code
 * instead of thrown. Malformed input and an uninitialised core still throw. */
export declare function verifyDeliveryReceiptDetail(record: DeliveryReceiptRecord, expectedProvider: Uint8Array, chainId: string, now: Date): Promise<{
    valid: true;
} | {
    valid: false;
    code: DeliveryReceiptCode;
    message: string;
}>;
/** Signs a root-tx-chain registry record (secp256k1 via the Rust core). */
export declare function signRegistryRecord(privateKey: Uint8Array, chainId: string, record: RegistryRecord, issuedAtUnix: number): Promise<SignedMessageEnvelope>;
/**
 * Verifies a signed root-tx-chain registry record. `expectedRootAddress` and
 * `expectedRootRegistryId` are the trusted root identity / immutable root registry
 * id and MUST come from configuration — never from the request or record.
 */
export declare function verifyRegistryRecord(signed: SignedMessageEnvelope, expectedRootAddress: string, expectedRootRegistryId: string, now: Date): Promise<RegistryRecord>;
/** Signs a bond-hold request bound to the root registry id. */
export declare function signBondHold(privateKey: Uint8Array, rootRegistryId: string, hold: BondHold, issuedAtUnix: number): Promise<SignedMessageEnvelope>;
/** Verifies a bond-hold request. */
export declare function verifyBondHold(signed: SignedMessageEnvelope, expectedRootRegistryId: string, now: Date): Promise<BondHold>;
/** Signs a bond-release request bound to the boot node chain id. */
export declare function signBondRelease(privateKey: Uint8Array, bootNodeChainId: string, release: BondRelease, issuedAtUnix: number): Promise<SignedMessageEnvelope>;
/** Verifies a bond-release request. */
export declare function verifyBondRelease(signed: SignedMessageEnvelope, expectedBootNodeChainId: string, now: Date): Promise<BondRelease>;
/** Signs the new boot-node key's enrollment challenge, binding the operator claim into the
 * signed payload (operator-to-key binding, DEC-2). Thin pass-through to the Rust core. */
export declare function signBootnodeEnrollChallenge(privateKey: Uint8Array, chainId: string, nonce: string, issuedAtUnix: number, expiresAtUnix: number, operator: string, claims: Uint8Array): Promise<SignedMessageEnvelope>;
/** Signs the root owner's approval of a challenge. The approval covers the challenge's base64
 * envelope AND the boot-node public key (`bootPublicKey`, base64, the challenge signer's key),
 * so it cannot be moved onto a challenge re-signed under another key. Thin pass-through to the
 * Rust core. */
export declare function signBootnodeEnrollApproval(rootKey: Uint8Array, chainId: string, nonce: string, issuedAtUnix: number, expiresAtUnix: number, challengeEnvelope: string, bootPublicKey: string): Promise<SignedMessageEnvelope>;
/** Stable enrollment refusal codes returned by the Rust core (BootnodeEnrollFailure). Wire
 * contract, mirrored verbatim from the Go binding; do not rename. */
export type BootnodeEnrollCode = 'challenge_encoding' | 'challenge_malformed' | 'challenge_domain' | 'challenge_window' | 'challenge_public_key' | 'challenge_address' | 'challenge_signature' | 'operator_mismatch' | 'approval_untrusted_root' | 'approval_encoding' | 'approval_malformed' | 'approval_domain' | 'approval_window' | 'approval_public_key' | 'approval_address' | 'approval_signature' | 'approval_payload_mismatch';
/** Verifies an approved enrollment without consuming its nonce. On rejection, `code` is the
 * core's stable reason code. A valid result carries the nonce the host must consume. */
export declare function verifyBootnodeEnrollmentDetail(enrollment: BootnodeEnrollment, expectedRootPublicKey: string, expectedOperator: string, now: Date): Promise<{
    valid: true;
    nonce: string;
} | {
    valid: false;
    code: BootnodeEnrollCode;
    message: string;
}>;
/** Verifies an approved enrollment, enforcing operator match and replay prevention. Cryptographic
 * verification is delegated to the Rust core, which authenticates the full approval→challenge→root
 * binding and returns the consumed nonce. The host then durably consumes that nonce through its own
 * atomic NonceStore: a replay (already consumed) yields false even though the crypto check passed.
 * Thin pass-through to the Rust core. */
export declare function verifyBootnodeEnrollment(enrollment: BootnodeEnrollment, expectedRootPublicKey: string, expectedOperator: string, store: import('./nonceStore.js').NonceStore, now: Date): Promise<boolean>;
/** True when `signed` is exactly the canonical encoding of `expected` with a valid signature. */
export declare function verifyMessageEnvelope(signed: SignedMessageEnvelope, expected: MessageEnvelope): Promise<boolean>;
export declare function marshalRelayEnvelope(envelope: RelayEnvelope): Uint8Array;
export declare function parseRelayEnvelope(data: Uint8Array): ParsedRelayEnvelope;
/** Creates a CLI-supervisor relay envelope with a SHA-256 payload binding. */
export declare function newCLISupervisorRelay(params: CLISupervisorRelayParams): RelayEnvelope;
/** Signs the canonical relay-response message derived from a relay envelope. */
export declare function signCLISupervisorRelayResponse(privateKey: Uint8Array, envelope: RelayEnvelope, chainId: string): Promise<SignedMessageEnvelope>;
export declare function marshalWasmPublicationPayload(payload: WasmPublicationPayload): Uint8Array;
export declare function marshalWasmManifestPayload(p: WasmManifestPayload): Uint8Array;
export declare function parseWasmManifestPayload(data: Uint8Array): WasmManifestPayload;
export declare const RAW_SIGN_ALLOWED_PURPOSES: readonly ["failover-identity"];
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
export declare function validateRawSign(request: RawSignRequest): void;
/** Independent known-answer vector (core/src/secrets.rs raw_sign_kat). Frozen once:
 * private key 1 → the secp256k1 generator point G. The OpenBao plugin signs with
 * dcrd and must reproduce `sig64Hex` for `digestHex` exactly, proving the 64-byte
 * r||s compact format is byte-identical to legacy dcrd SignCompact(..., true)[1:]. */
export declare const RAW_SIGN_KAT: {
    privHex: string;
    digestHex: string;
    compactHex: string;
    sig64Hex: string;
    pubHex: string;
    recoveryByte: number;
};
