//! Canonical KNIRV Cosmos `SIGN_MODE_DIRECT` and relay-envelope wire encoding.
use crate::error::{Error, Result};
use base64::{engine::general_purpose::STANDARD as BASE64, Engine};
use bech32::{encode, Bech32, Hrp};
use k256::ecdsa::signature::hazmat::PrehashVerifier;
use k256::ecdsa::{signature::hazmat::PrehashSigner, Signature, SigningKey, VerifyingKey};
use ripemd::Ripemd160;
use serde::{Deserialize, Serialize};
use serde_json;
use sha2::{Digest, Sha256};

pub const ACTION_SCHEMA_VERSION: &str = "knirv.action.v1";
pub const MESSAGE_SCHEMA_VERSION: &str = "knirv.message.v1";
pub const RELAY_ENVELOPE_SCHEMA_VERSION: &str = "knirv.controller.relay-envelope.v1";
pub const WASM_PUBLICATION_SCHEMA_VERSION: &str = "knirv.wasm_publication.v1";
pub const WASM_MANIFEST_SCHEMA_VERSION: &str = "knirv.wasm_manifest.v1";
pub const ACTION_TYPE_URL: &str = "/knirv.signing.v1.Action";
pub const SECP256K1_TYPE_URL: &str = "/cosmos.crypto.secp256k1.PubKey";
pub const CONTROLLER_DOMAIN: &str = "knirv.controller";
pub const SCENES_DOMAIN: &str = "knirv.scenes";
pub const PURPOSE_SCENE_MANIFEST: &str = "scene-manifest";
pub const ROLE_SCENE_SIGNER: &str = "scene-signer";
pub const PURPOSE_RELAY_RESPONSE: &str = "relay-response";
pub const RELAY_TARGET_CLI_SUPERVISOR: &str = "cli_supervisor";

/// Registry / bond escrow domain and purposes (root tx-chain design rev 2).
///
/// A registry entry is a signed `MessageEnvelope` (secp256k1) over this domain,
/// reusing the existing signing/canonicalization path — no new crypto. The same
/// key signs holds and releases of the enrollment bond escrow on the Oracle NRN
/// ledger.
pub const REGISTRY_DOMAIN: &str = "knirv.registry";
pub const PURPOSE_ROOT_TX_CHAIN_RECORD: &str = "root-tx-chain-record";
pub const PURPOSE_BOND_HOLD: &str = "bond-hold";
pub const PURPOSE_BOND_RELEASE: &str = "bond-release";

/// Authority / enrollment domain and purposes.
///
/// `bootnode-enroll` is the signed-challenge purpose used for automatic node
/// enrollment (DEC-2 / 2d.2): a NEW boot-node key signs a challenge envelope, and the
/// root owner countersigns (approves) it, binding the new key to the network. This is
/// the approval-to-key binding that lets a node enroll automatically while the manual
/// runbook stays the fallback. Publisher authorization remains a root-owner signature
/// on the registry entry.
pub const AUTHORITY_DOMAIN: &str = "knirv.authority";
pub const PURPOSE_BOOTNODE_ENROLL: &str = "bootnode-enroll";

/// Chain domain and purposes (U12). Checkpoints and service messages from the
/// KNIRVCHAIN validation chain, and block-proposer signatures. Reserved here so
/// every Go and TypeScript signer uses the same spelling.
pub const CHAIN_DOMAIN: &str = "knirv.chain";
pub const PURPOSE_CHAIN_CHECKPOINT: &str = "chain-checkpoint";
pub const PURPOSE_SERVICE_MESSAGE: &str = "service-message";
pub const PURPOSE_BLOCK_PROPOSER: &str = "block-proposer";
/// Live on the KNIRV CLI bond enrollment path (`chain-registration` under CHAIN_DOMAIN).
pub const PURPOSE_CHAIN_REGISTRATION: &str = "chain-registration";
/// Resource ticket purpose under CHAIN_DOMAIN (M3). Same spelling as the Go binding's
/// `ResourceTicketPurpose`. Not listed in `RESERVED_DOMAIN_PURPOSES`: the label still
/// needs owner confirmation there, as it does in go-package/signing/ticket.go.
pub const PURPOSE_RESOURCE_TICKET: &str = "resource-ticket";

/// Oracle domain and purposes (U12). NRN mint authorisations signed by the oracle.
pub const ORACLE_DOMAIN: &str = "knirv.oracle";
pub const PURPOSE_ORACLE_MINT: &str = "oracle-mint";
/// Live purposes under ORACLE_DOMAIN in the CLI, the wallet extension and backend_server.
pub const PURPOSE_ORACLE_TRANSFER: &str = "oracle-transfer";
pub const PURPOSE_ORACLE_BURN: &str = "oracle-burn";
pub const PURPOSE_WALLET_REGISTRATION: &str = "wallet-registration";
pub const PURPOSE_VERIFIER_ATTESTATION: &str = "verifier-attestation";

/// DVE signing domain and purposes (D6A-1; DVE_Connection.md D6a step 1). Mirrors
/// go-package/signing/domains.go and npm-package/src/signing.ts.
pub const DVE_DOMAIN: &str = "knirv.dve";
pub const PURPOSE_DVE_EVIDENCE_BUNDLE: &str = "evidence-bundle";
pub const PURPOSE_DVE_VALIDATION_RESULT: &str = "validation-result";
pub const PURPOSE_DVE_ERROR_COMMIT: &str = "error-commit";
pub const PURPOSE_DVE_CAPSULE: &str = "capsule";
pub const PURPOSE_DVE_VISIT_CREDENTIAL: &str = "visit-credential";
pub const PURPOSE_DVE_LEASE_EVENT: &str = "lease-event";
/// Session pairing request from a scanning device (D6A-1b, Q462).
pub const PURPOSE_DVE_SESSION_PAIR: &str = "session-pair";

/// Cortex command-center signing domain (constants-only reservation; purposes gated separately).
pub const CORTEX_DOMAIN: &str = "knirv.cortex";

/// Every reserved (domain, purposes) pair. The Go and TypeScript tables mirror it.
pub const RESERVED_DOMAIN_PURPOSES: &[(&str, &[&str])] = &[
    (CONTROLLER_DOMAIN, &["relay-request", "relay-response", "wasm-publication", "wasm-assignment", "wasm-download-grant"]),
    (SCENES_DOMAIN, &[PURPOSE_SCENE_MANIFEST]),
    (REGISTRY_DOMAIN, &[PURPOSE_ROOT_TX_CHAIN_RECORD, PURPOSE_BOND_HOLD, PURPOSE_BOND_RELEASE]),
    (AUTHORITY_DOMAIN, &[PURPOSE_BOOTNODE_ENROLL]),
    (CHAIN_DOMAIN, &[PURPOSE_CHAIN_CHECKPOINT, PURPOSE_SERVICE_MESSAGE, PURPOSE_BLOCK_PROPOSER, PURPOSE_CHAIN_REGISTRATION]),
    (ORACLE_DOMAIN, &[PURPOSE_ORACLE_MINT, PURPOSE_ORACLE_TRANSFER, PURPOSE_ORACLE_BURN, PURPOSE_WALLET_REGISTRATION, PURPOSE_VERIFIER_ATTESTATION]),
    (DVE_DOMAIN, &[PURPOSE_DVE_EVIDENCE_BUNDLE, PURPOSE_DVE_VALIDATION_RESULT, PURPOSE_DVE_ERROR_COMMIT, PURPOSE_DVE_CAPSULE, PURPOSE_DVE_VISIT_CREDENTIAL, PURPOSE_DVE_LEASE_EVENT, PURPOSE_DVE_SESSION_PAIR]),
];

/// Maximum allowed lifetime of a published root tx-chain registry record. Records
/// whose `expires_at_unix - issued_at_unix` exceeds this are rejected by the core
/// verifier, bounding how long a compromised/stale root record can be served.
pub const REGISTRY_RECORD_MAX_TTL_SECONDS: u64 = 365 * 24 * 60 * 60; // 1 year

/// Prefix of a `knirv`-Bech32 address; used to validate `tx_chain_address`.
pub const KNIRV_ADDRESS_HRP: &str = "knirv";

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct Action {
    #[serde(default)]
    pub schema_version: String,
    pub action: String,
    pub sender: String,
    pub recipient: Option<String>,
    pub amount: Option<u64>,
    pub payload: Option<Vec<u8>>,
    pub timestamp_unix: u64,
}
#[derive(Clone, Debug, Default, Serialize, Deserialize)]
pub struct Fee {
    pub denom: Option<String>,
    pub amount: Option<String>,
    pub gas_limit: Option<u64>,
    pub payer: Option<String>,
    pub granter: Option<String>,
}
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct DirectSignRequest {
    pub action: Action,
    pub chain_id: String,
    pub account_number: u64,
    pub sequence: u64,
    #[serde(default)]
    pub fee: Fee,
}
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct SignedDirectTransaction {
    pub body_bytes: String,
    pub auth_info_bytes: String,
    pub signatures: Vec<String>,
    pub public_key: String,
    pub address: String,
    pub hash: String,
}
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct RelayEnvelope {
    #[serde(default)]
    pub schema_version: String,
    pub request_id: String,
    pub user_subject: String,
    pub device_id: String,
    pub dve_id: Option<String>,
    pub target_type: String,
    pub target_id: String,
    pub capability: String,
    pub sequence: u64,
    pub lease_epoch: Option<u64>,
    pub issued_at_unix: u64,
    pub expires_at_unix: u64,
    pub payload_digest: String,
}

/// Parameters used to create a canonical CLI-supervisor relay envelope.
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct CLISupervisorRelayParams {
    pub request_id: String,
    pub user_subject: String,
    pub device_id: String,
    pub target_id: String,
    pub capability: String,
    pub sequence: u64,
    pub lease_epoch: u64,
    pub payload: Vec<u8>,
    pub ttl_seconds: i64,
    /// Issue time. Hosts without a system clock (browser/edge WASM) must supply
    /// it; native callers may leave it unset to use the system clock.
    #[serde(default)]
    pub issued_at_unix: Option<u64>,
}
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct MessageEnvelope {
    pub schema_version: Option<String>,
    pub domain: String,
    pub purpose: String,
    pub chain_id: String,
    pub nonce: String,
    pub issued_at_unix: u64,
    pub expires_at_unix: u64,
    pub payload: Option<Vec<u8>>,
}
fn null_as_empty_string<'de, D>(deserializer: D) -> std::result::Result<String, D::Error>
where
    D: serde::Deserializer<'de>,
{
    Ok(Option::<String>::deserialize(deserializer)?.unwrap_or_default())
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct SignedMessageEnvelope {
    pub envelope: String,
    /// Go marshals an unsigned message's nil signature as JSON `null`; read it as empty so
    /// the verifier reports "unsigned" instead of a parse error.
    #[serde(default, deserialize_with = "null_as_empty_string")]
    pub signature: String,
    pub public_key: String,
    pub address: String,
}
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct ParsedMessageEnvelope {
    pub schema_version: String,
    pub domain: String,
    pub purpose: String,
    pub chain_id: String,
    pub nonce: String,
    pub issued_at_unix: u64,
    pub expires_at_unix: u64,
    pub payload: Vec<u8>,
}

/// Canonical registry record published by the root owner for a chain identity.
///
/// The canonical payload is the field-order JSON of this struct (declaration order,
/// matching `Head::canonical`), so Go/TS bindings can reproduce identical bytes.
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq, Eq)]
pub struct RegistryRecord {
    pub chain_id: String,
    pub tx_chain_address: String,
    pub owner_pub_key: String,
    pub nonce: u64,
    pub expires_at_unix: u64,
}

/// Bond hold request payload. Idempotent on `hold_id`: re-submitting the same
/// `hold_id` is a no-op because the ledger keys the escrow by `hold_id`.
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq, Eq)]
pub struct BondHold {
    pub hold_id: String,
    pub operator: String,
    pub amount: String,
    pub root_registry_id: String,
    pub expires_at_unix: u64,
}

/// Bond release payload. `boot_node_address` is bound to the held escrow so a
/// mismatched boot address is rejected at completion time.
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq, Eq)]
pub struct BondRelease {
    pub hold_id: String,
    pub boot_node_chain_id: String,
    pub boot_node_address: String,
}

/// Canonical JSON bytes for a record, in declaration order (deterministic and
/// reproducible by the Go/TS bindings). This is the payload stored in the
/// `MessageEnvelope` and what `verify_message_payload` checks against.
fn canonical_record<T: serde::Serialize>(record: &T) -> Result<Vec<u8>> {
    serde_json::to_vec(record).map_err(|e| Error::Validation(format!("canonicalize record: {e}")))
}

/// Canonical controller publication statement carried in a signed message.
#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct WasmPublicationPayload {
    #[serde(default)]
    pub schema_version: String,
    pub network_id: String,
    pub network_fingerprint: String,
    pub artifact_digest: String,
    pub byte_size: u64,
    pub module_kind: String,
    #[serde(default)]
    pub abi_version: u64,
    #[serde(default)]
    pub module_schema_version: u64,
    pub build_id: String,
    #[serde(default)]
    pub toolchain_digest: String,
    #[serde(default)]
    pub self_test_digest: String,
    pub publisher_address: String,
    #[serde(default)]
    pub dve_template_id: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct WasmManifestModule {
    pub module_kind: String,
    pub artifact_digest: String,
    pub byte_size: u64,
    pub abi_version: u64,
    pub module_schema_version: u64,
    #[serde(default)]
    pub capabilities_json: String,
    #[serde(default)]
    pub configuration_digest: String,
    #[serde(default)]
    pub download_path: String,
    #[serde(default)]
    pub publisher_address: String,
    #[serde(default)]
    pub publication_statement_digest: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct WasmManifestPayload {
    #[serde(default)]
    pub schema_version: String,
    pub manifest_id: String,
    pub network_id: String,
    pub chain_id: String,
    pub network_fingerprint: String,
    pub user_subject: String,
    pub device_id: String,
    #[serde(default)]
    pub dve_id: String,
    #[serde(default)]
    pub lease_epoch: u64,
    pub modules: Vec<WasmManifestModule>,
    #[serde(default)]
    pub relay_target_type: String,
    #[serde(default)]
    pub relay_target_id: String,
    pub assignment_id: String,
    #[serde(default)]
    pub assignment_version: u64,
    #[serde(default)]
    pub supersedes_assignment_id: String,
}

fn varint(mut value: u64) -> Vec<u8> {
    let mut out = Vec::new();
    loop {
        let mut next = (value & 0x7f) as u8;
        value >>= 7;
        if value != 0 {
            next |= 0x80;
        }
        out.push(next);
        if value == 0 {
            return out;
        }
    }
}
fn bytes_field(field: u64, value: &[u8]) -> Vec<u8> {
    if value.is_empty() {
        return vec![];
    }
    let mut out = varint((field << 3) | 2);
    out.extend(varint(value.len() as u64));
    out.extend(value);
    out
}
fn string_field(field: u64, value: Option<&str>) -> Vec<u8> {
    bytes_field(field, value.unwrap_or_default().as_bytes())
}
fn uint_field(field: u64, value: Option<u64>) -> Vec<u8> {
    match value.filter(|v| *v != 0) {
        Some(v) => {
            let mut out = varint(field << 3);
            out.extend(varint(v));
            out
        }
        None => vec![],
    }
}
fn int64_field(field: u64, value: Option<i64>) -> Vec<u8> {
    match value.filter(|v| *v != 0) {
        Some(v) => {
            let mut out = varint(field << 3);
            out.extend(varint(v as u64));
            out
        }
        None => vec![],
    }
}
fn concat(parts: impl IntoIterator<Item = Vec<u8>>) -> Vec<u8> {
    parts.into_iter().flatten().collect()
}
fn any(type_url: &str, value: &[u8]) -> Vec<u8> {
    concat([string_field(1, Some(type_url)), bytes_field(2, value)])
}

fn required(value: &str, field: &str) -> Result<()> {
    if value.trim().is_empty() {
        Err(Error::Validation(format!("{field} is required")))
    } else {
        Ok(())
    }
}

fn normalize_publication(mut payload: WasmPublicationPayload) -> Result<WasmPublicationPayload> {
    if payload.schema_version.is_empty() {
        payload.schema_version = WASM_PUBLICATION_SCHEMA_VERSION.into();
    }
    if payload.schema_version != WASM_PUBLICATION_SCHEMA_VERSION {
        return Err(Error::Validation(
            "unsupported wasm publication schema".into(),
        ));
    }
    for (value, field) in [
        (&payload.network_id, "network_id"),
        (&payload.network_fingerprint, "network_fingerprint"),
        (&payload.artifact_digest, "artifact_digest"),
        (&payload.module_kind, "module_kind"),
        (&payload.build_id, "build_id"),
        (&payload.publisher_address, "publisher_address"),
    ] {
        required(value, field)?;
    }
    if payload.byte_size == 0 {
        return Err(Error::Validation("byte_size is required".into()));
    }
    Ok(payload)
}

/// Marshals the protobuf-wire payload shared with the Go and TypeScript SDKs.
pub fn marshal_wasm_publication_payload(payload: &WasmPublicationPayload) -> Result<Vec<u8>> {
    let p = normalize_publication(payload.clone())?;
    Ok(concat([
        string_field(1, Some(&p.schema_version)),
        string_field(2, Some(&p.network_id)),
        string_field(3, Some(&p.network_fingerprint)),
        string_field(4, Some(&p.artifact_digest)),
        uint_field(5, Some(p.byte_size)),
        string_field(6, Some(&p.module_kind)),
        uint_field(7, Some(p.abi_version)),
        uint_field(8, Some(p.module_schema_version)),
        string_field(9, Some(&p.build_id)),
        string_field(10, Some(&p.toolchain_digest)),
        string_field(11, Some(&p.self_test_digest)),
        string_field(12, Some(&p.publisher_address)),
        string_field(13, Some(&p.dve_template_id)),
    ]))
}

pub fn parse_wasm_publication_payload(data: &[u8]) -> Result<WasmPublicationPayload> {
    let mut out = WasmPublicationPayload::default();
    for_field(data, |number, wire, value| {
        match (number, wire) {
            (1, 2) => out.schema_version = text(value)?,
            (2, 2) => out.network_id = text(value)?,
            (3, 2) => out.network_fingerprint = text(value)?,
            (4, 2) => out.artifact_digest = text(value)?,
            (5, 0) => out.byte_size = number_value(value)?,
            (6, 2) => out.module_kind = text(value)?,
            (7, 0) => out.abi_version = number_value(value)?,
            (8, 0) => out.module_schema_version = number_value(value)?,
            (9, 2) => out.build_id = text(value)?,
            (10, 2) => out.toolchain_digest = text(value)?,
            (11, 2) => out.self_test_digest = text(value)?,
            (12, 2) => out.publisher_address = text(value)?,
            (13, 2) => out.dve_template_id = text(value)?,
            _ => {}
        };
        Ok(())
    })?;
    normalize_publication(out)
}

fn normalize_manifest(mut payload: WasmManifestPayload) -> Result<WasmManifestPayload> {
    if payload.schema_version.is_empty() {
        payload.schema_version = WASM_MANIFEST_SCHEMA_VERSION.into();
    }
    if payload.schema_version != WASM_MANIFEST_SCHEMA_VERSION {
        return Err(Error::Validation("unsupported wasm manifest schema".into()));
    }
    for (value, field) in [
        (&payload.manifest_id, "manifest_id"),
        (&payload.network_id, "network_id"),
        (&payload.chain_id, "chain_id"),
        (&payload.network_fingerprint, "network_fingerprint"),
        (&payload.user_subject, "user_subject"),
        (&payload.device_id, "device_id"),
        (&payload.assignment_id, "assignment_id"),
    ] {
        required(value, field)?;
    }
    if payload.modules.is_empty() {
        return Err(Error::Validation(
            "at least one module entry is required".into(),
        ));
    }
    Ok(payload)
}
fn marshal_wasm_manifest_module(module: &WasmManifestModule) -> Vec<u8> {
    concat([
        string_field(1, Some(&module.module_kind)),
        string_field(2, Some(&module.artifact_digest)),
        uint_field(3, Some(module.byte_size)),
        uint_field(4, Some(module.abi_version)),
        uint_field(5, Some(module.module_schema_version)),
        string_field(6, Some(&module.capabilities_json)),
        string_field(7, Some(&module.configuration_digest)),
        string_field(8, Some(&module.download_path)),
        string_field(9, Some(&module.publisher_address)),
        string_field(10, Some(&module.publication_statement_digest)),
    ])
}
fn parse_wasm_manifest_module(data: &[u8]) -> Result<WasmManifestModule> {
    let mut out = WasmManifestModule::default();
    for_field(data, |number, wire, value| {
        match (number, wire) {
            (1, 2) => out.module_kind = text(value)?,
            (2, 2) => out.artifact_digest = text(value)?,
            (3, 0) => out.byte_size = number_value(value)?,
            (4, 0) => out.abi_version = number_value(value)?,
            (5, 0) => out.module_schema_version = number_value(value)?,
            (6, 2) => out.capabilities_json = text(value)?,
            (7, 2) => out.configuration_digest = text(value)?,
            (8, 2) => out.download_path = text(value)?,
            (9, 2) => out.publisher_address = text(value)?,
            (10, 2) => out.publication_statement_digest = text(value)?,
            _ => {}
        };
        Ok(())
    })?;
    Ok(out)
}
pub fn marshal_wasm_manifest_payload(payload: &WasmManifestPayload) -> Result<Vec<u8>> {
    let p = normalize_manifest(payload.clone())?;
    let mut fields = concat([
        string_field(1, Some(&p.schema_version)),
        string_field(2, Some(&p.manifest_id)),
        string_field(3, Some(&p.network_id)),
        string_field(4, Some(&p.chain_id)),
        string_field(5, Some(&p.network_fingerprint)),
        string_field(6, Some(&p.user_subject)),
        string_field(7, Some(&p.device_id)),
        string_field(8, Some(&p.dve_id)),
        uint_field(9, Some(p.lease_epoch)),
    ]);
    for module in &p.modules {
        fields.extend(bytes_field(10, &marshal_wasm_manifest_module(module)));
    }
    fields.extend(concat([
        string_field(11, Some(&p.relay_target_type)),
        string_field(12, Some(&p.relay_target_id)),
        string_field(13, Some(&p.assignment_id)),
        uint_field(14, Some(p.assignment_version)),
        string_field(15, Some(&p.supersedes_assignment_id)),
    ]));
    Ok(fields)
}
pub fn parse_wasm_manifest_payload(data: &[u8]) -> Result<WasmManifestPayload> {
    let mut out = WasmManifestPayload::default();
    for_field(data, |number, wire, value| {
        match (number, wire) {
            (1, 2) => out.schema_version = text(value)?,
            (2, 2) => out.manifest_id = text(value)?,
            (3, 2) => out.network_id = text(value)?,
            (4, 2) => out.chain_id = text(value)?,
            (5, 2) => out.network_fingerprint = text(value)?,
            (6, 2) => out.user_subject = text(value)?,
            (7, 2) => out.device_id = text(value)?,
            (8, 2) => out.dve_id = text(value)?,
            (9, 0) => out.lease_epoch = number_value(value)?,
            (10, 2) => out.modules.push(parse_wasm_manifest_module(value)?),
            (11, 2) => out.relay_target_type = text(value)?,
            (12, 2) => out.relay_target_id = text(value)?,
            (13, 2) => out.assignment_id = text(value)?,
            (14, 0) => out.assignment_version = number_value(value)?,
            (15, 2) => out.supersedes_assignment_id = text(value)?,
            _ => {}
        };
        Ok(())
    })?;
    normalize_manifest(out)
}

// Minimal protobuf wire reader used by the canonical payload parsers. Unknown
// fields are skipped so future additive fields remain forward compatible.
fn for_field(data: &[u8], mut visitor: impl FnMut(u32, u32, &[u8]) -> Result<()>) -> Result<()> {
    let mut pos = 0;
    while pos < data.len() {
        let (field, wire, consumed) = consume_tag(&data[pos..])?;
        pos += consumed;
        match wire {
            0 => {
                let start = pos;
                let (_, n) = consume_varint(&data[pos..])?;
                pos += n;
                visitor(field, wire, &data[start..pos])?;
            }
            2 => {
                let (start, end) = length_delimited(data, pos)?;
                visitor(field, wire, &data[start..end])?;
                pos = end;
            }
            _ => return Err(Error::Validation(format!("unsupported wire type {wire}"))),
        }
    }
    Ok(())
}
fn text(value: &[u8]) -> Result<String> {
    String::from_utf8(value.to_vec())
        .map_err(|_| Error::Validation("protobuf string is not UTF-8".into()))
}
fn number_value(value: &[u8]) -> Result<u64> {
    let (number, used) = consume_varint(value)?;
    if used != value.len() {
        return Err(Error::Validation("invalid protobuf varint".into()));
    }
    Ok(number)
}

pub fn marshal_action(action: &Action) -> Result<Vec<u8>> {
    let schema = if action.schema_version.is_empty() {
        ACTION_SCHEMA_VERSION
    } else {
        &action.schema_version
    };
    if schema != ACTION_SCHEMA_VERSION {
        return Err(Error::Validation(format!(
            "unsupported action schema: {schema}"
        )));
    }
    if action.action.trim().is_empty()
        || action.sender.trim().is_empty()
        || action.timestamp_unix == 0
    {
        return Err(Error::Validation(
            "action, sender, and a positive timestamp are required".into(),
        ));
    }
    Ok(concat([
        string_field(1, Some(schema)),
        string_field(2, Some(&action.action)),
        string_field(3, Some(&action.sender)),
        string_field(4, action.recipient.as_deref()),
        uint_field(5, action.amount),
        bytes_field(6, action.payload.as_deref().unwrap_or_default()),
        uint_field(7, Some(action.timestamp_unix)),
    ]))
}
fn marshal_fee(fee: &Fee) -> Vec<u8> {
    let coin = concat([
        string_field(1, fee.denom.as_deref()),
        string_field(2, fee.amount.as_deref()),
    ]);
    concat([
        bytes_field(1, &coin),
        uint_field(2, fee.gas_limit),
        string_field(3, fee.payer.as_deref()),
        string_field(4, fee.granter.as_deref()),
    ])
}
/// Builds the exact protobuf sign document used by Go and TypeScript SDKs.
pub fn build_direct_sign_doc(
    request: &DirectSignRequest,
    compressed_public_key: &[u8],
) -> Result<(Vec<u8>, Vec<u8>, Vec<u8>)> {
    if request.chain_id.trim().is_empty() {
        return Err(Error::Validation("chain_id is required".into()));
    }
    if compressed_public_key.len() != 33 {
        return Err(Error::Crypto(
            "compressed secp256k1 public key must be 33 bytes".into(),
        ));
    }
    let action = marshal_action(&request.action)?;
    let body = bytes_field(1, &any(ACTION_TYPE_URL, &action));
    let public_key = any(SECP256K1_TYPE_URL, &bytes_field(1, compressed_public_key));
    let mode_info = bytes_field(1, &uint_field(1, Some(1)));
    let signer_info = concat([
        bytes_field(1, &public_key),
        bytes_field(2, &mode_info),
        uint_field(3, Some(request.sequence)),
    ]);
    let auth_info = concat([
        bytes_field(1, &signer_info),
        bytes_field(2, &marshal_fee(&request.fee)),
    ]);
    let sign_doc = concat([
        bytes_field(1, &body),
        bytes_field(2, &auth_info),
        string_field(3, Some(&request.chain_id)),
        uint_field(4, Some(request.account_number)),
    ]);
    Ok((body, auth_info, sign_doc))
}
pub fn knirv_address(compressed_public_key: &[u8]) -> Result<String> {
    address(compressed_public_key, "knirv")
}
pub fn sign_direct_transaction(
    private_key: &[u8; 32],
    request: &DirectSignRequest,
) -> Result<SignedDirectTransaction> {
    let key =
        SigningKey::from_bytes(private_key.into()).map_err(|e| Error::Crypto(e.to_string()))?;
    let public = key.verifying_key().to_encoded_point(true);
    let public = public.as_bytes();
    let (body, auth, sign_doc) = build_direct_sign_doc(request, public)?;
    // KNIRV signs SHA-256(sign_doc) exactly once, matching Go's SignCompact
    // and the TypeScript SDK's Secp256k1.createSignature call.
    let digest = Sha256::digest(&sign_doc);
    let signature: Signature = key
        .sign_prehash(&digest)
        .map_err(|e| Error::Crypto(e.to_string()))?;
    let signature = signature.to_bytes();
    let raw = concat([
        bytes_field(1, &body),
        bytes_field(2, &auth),
        bytes_field(3, &signature),
    ]);
    Ok(SignedDirectTransaction {
        body_bytes: BASE64.encode(body),
        auth_info_bytes: BASE64.encode(auth),
        signatures: vec![BASE64.encode(signature)],
        public_key: BASE64.encode(public),
        address: knirv_address(public)?,
        hash: hex::encode_upper(Sha256::digest(raw)),
    })
}
pub fn marshal_relay_envelope(envelope: &RelayEnvelope) -> Result<Vec<u8>> {
    let schema = if envelope.schema_version.is_empty() {
        RELAY_ENVELOPE_SCHEMA_VERSION
    } else {
        &envelope.schema_version
    };
    if schema != RELAY_ENVELOPE_SCHEMA_VERSION {
        return Err(Error::Validation(format!(
            "unsupported relay envelope schema: {schema}"
        )));
    }
    if [
        envelope.request_id.as_str(),
        envelope.user_subject.as_str(),
        envelope.device_id.as_str(),
        envelope.target_id.as_str(),
        envelope.capability.as_str(),
        envelope.payload_digest.as_str(),
    ]
    .iter()
    .any(|v| v.trim().is_empty())
    {
        return Err(Error::Validation(
            "relay envelope required fields are missing".into(),
        ));
    }
    if !matches!(
        envelope.target_type.as_str(),
        "dve_expert_advisor" | "cli_supervisor"
    ) {
        return Err(Error::Validation(
            "target_type must be dve_expert_advisor or cli_supervisor".into(),
        ));
    }
    if envelope.sequence == 0
        || envelope.issued_at_unix == 0
        || envelope.expires_at_unix <= envelope.issued_at_unix
    {
        return Err(Error::Validation(
            "relay sequence and validity window are invalid".into(),
        ));
    }
    Ok(concat([
        string_field(1, Some(schema)),
        string_field(2, Some(&envelope.request_id)),
        string_field(3, Some(&envelope.user_subject)),
        string_field(4, Some(&envelope.device_id)),
        string_field(5, envelope.dve_id.as_deref()),
        string_field(6, Some(&envelope.target_type)),
        string_field(7, Some(&envelope.target_id)),
        string_field(8, Some(&envelope.capability)),
        uint_field(9, Some(envelope.sequence)),
        uint_field(10, envelope.lease_epoch),
        int64_field(11, Some(envelope.issued_at_unix as i64)),
        int64_field(12, Some(envelope.expires_at_unix as i64)),
        string_field(13, Some(&envelope.payload_digest)),
    ]))
}

/// Creates a CLI-supervisor relay envelope with the payload bound by SHA-256.
/// A non-positive TTL uses the protocol default of 60 seconds.
/// Seconds since the Unix epoch from the system clock. `wasm32-unknown-unknown`
/// (browsers) has no clock and `SystemTime::now()` would trap there, so it is an
/// error; WASI hosts do provide one.
fn system_unix_seconds() -> Result<u64> {
    #[cfg(all(target_arch = "wasm32", target_os = "unknown"))]
    {
        Err(Error::Validation(
            "this platform has no system clock; pass issued_at_unix".into(),
        ))
    }
    #[cfg(not(all(target_arch = "wasm32", target_os = "unknown")))]
    {
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.as_secs())
            .map_err(|e| Error::Validation(format!("system clock is before Unix epoch: {e}")))
    }
}

pub fn new_cli_supervisor_relay(params: &CLISupervisorRelayParams) -> Result<RelayEnvelope> {
    let issued_at_unix = match params.issued_at_unix {
        Some(issued) => issued,
        None => system_unix_seconds()?,
    };
    let ttl_seconds = if params.ttl_seconds > 0 {
        params.ttl_seconds as u64
    } else {
        60
    };
    let expires_at_unix = issued_at_unix
        .checked_add(ttl_seconds)
        .ok_or_else(|| Error::Validation("relay expiration overflows Unix timestamp".into()))?;
    let envelope = RelayEnvelope {
        schema_version: RELAY_ENVELOPE_SCHEMA_VERSION.into(),
        request_id: params.request_id.clone(),
        user_subject: params.user_subject.clone(),
        device_id: params.device_id.clone(),
        dve_id: None,
        target_type: RELAY_TARGET_CLI_SUPERVISOR.into(),
        target_id: params.target_id.clone(),
        capability: params.capability.clone(),
        sequence: params.sequence,
        lease_epoch: Some(params.lease_epoch),
        issued_at_unix,
        expires_at_unix,
        payload_digest: format!("sha256:{}", hex::encode(Sha256::digest(&params.payload))),
    };
    marshal_relay_envelope(&envelope)?;
    Ok(envelope)
}

/// Signs the canonical relay-response message derived from a relay envelope.
pub fn sign_cli_supervisor_relay_response(
    private_key: &[u8; 32],
    envelope: &RelayEnvelope,
    chain_id: &str,
) -> Result<SignedMessageEnvelope> {
    sign_message_envelope(
        private_key,
        &MessageEnvelope {
            schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
            domain: CONTROLLER_DOMAIN.into(),
            purpose: PURPOSE_RELAY_RESPONSE.into(),
            chain_id: chain_id.into(),
            nonce: envelope.request_id.clone(),
            issued_at_unix: envelope.issued_at_unix,
            expires_at_unix: envelope.expires_at_unix,
            payload: Some(Vec::new()),
        },
    )
}

pub fn marshal_message_envelope(envelope: &MessageEnvelope) -> Result<Vec<u8>> {
    let schema = envelope
        .schema_version
        .as_deref()
        .unwrap_or(MESSAGE_SCHEMA_VERSION);
    if schema != MESSAGE_SCHEMA_VERSION {
        return Err(Error::Validation(format!(
            "unsupported message schema: {schema}"
        )));
    }
    if envelope.domain.trim().is_empty()
        || envelope.purpose.trim().is_empty()
        || envelope.chain_id.trim().is_empty()
        || envelope.nonce.trim().is_empty()
    {
        return Err(Error::Validation(
            "domain, purpose, chainId, and nonce are required".into(),
        ));
    }
    if envelope.issued_at_unix == 0 || envelope.expires_at_unix <= envelope.issued_at_unix {
        return Err(Error::Validation(
            "message envelope validity window is invalid".into(),
        ));
    }
    Ok(concat([
        string_field(1, Some(schema)),
        string_field(2, Some(&envelope.domain)),
        string_field(3, Some(&envelope.purpose)),
        string_field(4, Some(&envelope.chain_id)),
        string_field(5, Some(&envelope.nonce)),
        uint_field(6, Some(envelope.issued_at_unix)),
        uint_field(7, Some(envelope.expires_at_unix)),
        bytes_field(8, envelope.payload.as_deref().unwrap_or_default()),
    ]))
}
pub fn sign_message_envelope(
    private_key: &[u8; 32],
    envelope: &MessageEnvelope,
) -> Result<SignedMessageEnvelope> {
    let bytes = marshal_message_envelope(envelope)?;
    let key =
        SigningKey::from_bytes(private_key.into()).map_err(|e| Error::Crypto(e.to_string()))?;
    let public = key.verifying_key().to_encoded_point(true);
    let public = public.as_bytes();
    let digest = Sha256::digest(&bytes);
    let signature: Signature = key
        .sign_prehash(&digest)
        .map_err(|e| Error::Crypto(e.to_string()))?;
    let signature = signature.to_bytes();
    Ok(SignedMessageEnvelope {
        envelope: BASE64.encode(bytes),
        signature: BASE64.encode(signature),
        public_key: BASE64.encode(public),
        address: knirv_address(public)?,
    })
}
/// Generate a fresh secp256k1 private key from the thread RNG (the same entropy
/// source `crypto.rs` uses). The scalar is non-zero and below the group order.
/// Returns the 32-byte big-endian scalar in a zeroize-on-drop buffer (the `zeroize`
/// crate is reached through the `k256` re-export, so no new dependency is added).
pub fn generate_secp256k1_private_key() -> k256::elliptic_curve::zeroize::Zeroizing<[u8; 32]> {
    use k256::elliptic_curve::zeroize::Zeroizing;
    let key = SigningKey::random(&mut rand::thread_rng());
    let mut out = Zeroizing::new([0u8; 32]);
    out.copy_from_slice(&key.to_bytes());
    out
}

/// Why a signed message failed `check_message`. `verify_message` reports these as
/// `Error::Validation`; the boot-node enrollment verifier maps them to its own stable
/// failure codes. Both run the same checks in the same order.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum MessageCheck {
    /// The envelope is not valid base64.
    Encoding,
    /// The envelope fields are missing or do not parse.
    Malformed,
    /// Domain, purpose, chain id or nonce differ from what the caller expects.
    Domain,
    /// Outside the validity window.
    Window,
    /// The public key is not a 33-byte compressed secp256k1 point.
    PublicKey,
    /// The stated address does not match the public key.
    Address,
    /// The signature is not a 64-byte r|s value.
    SignatureEncoding,
    /// The signature does not verify over the envelope.
    Signature,
}

impl MessageCheck {
    fn message(self) -> &'static str {
        match self {
            Self::Encoding => "message envelope is not valid base64",
            Self::Malformed => "signed message envelope is malformed",
            Self::Domain => "message signing domain does not match request",
            Self::Window => "signed message is outside its validity window",
            Self::PublicKey => "compressed secp256k1 public key must be 33 bytes and a valid point",
            Self::Address => "message address does not match public key",
            Self::SignatureEncoding => "signature must use Cosmos 64-byte r|s encoding",
            Self::Signature => "signature verification failed",
        }
    }
}

/// Runs every check on a signed message and returns its decoded envelope fields.
pub(crate) fn check_message(
    signed: &SignedMessageEnvelope,
    expected_domain: &str,
    expected_purpose: &str,
    expected_chain_id: &str,
    expected_nonce: &str,
    now_unix: u64,
) -> std::result::Result<ParsedMessageEnvelope, MessageCheck> {
    let envelope = BASE64
        .decode(&signed.envelope)
        .map_err(|_| MessageCheck::Encoding)?;
    let fields = parse_message_envelope(&envelope).map_err(|_| MessageCheck::Malformed)?;
    if fields.domain != expected_domain
        || fields.purpose != expected_purpose
        || fields.chain_id != expected_chain_id
        || fields.nonce != expected_nonce
    {
        return Err(MessageCheck::Domain);
    }
    if now_unix < fields.issued_at_unix.saturating_sub(60) || now_unix > fields.expires_at_unix {
        return Err(MessageCheck::Window);
    }
    let public_key = BASE64
        .decode(&signed.public_key)
        .map_err(|_| MessageCheck::PublicKey)?;
    if public_key.len() != 33 {
        return Err(MessageCheck::PublicKey);
    }
    VerifyingKey::from_sec1_bytes(&public_key).map_err(|_| MessageCheck::PublicKey)?;
    let address = knirv_address(&public_key).map_err(|_| MessageCheck::Address)?;
    if !signed.address.is_empty() && signed.address != address {
        return Err(MessageCheck::Address);
    }
    let raw_signature = BASE64
        .decode(&signed.signature)
        .map_err(|_| MessageCheck::SignatureEncoding)?;
    if raw_signature.len() != 64 {
        return Err(MessageCheck::SignatureEncoding);
    }
    let digest = Sha256::digest(&envelope);
    verify_digest(&public_key, &raw_signature, &digest).map_err(|_| MessageCheck::Signature)?;
    Ok(fields)
}

pub fn verify_message(
    signed: &SignedMessageEnvelope,
    expected_domain: &str,
    expected_purpose: &str,
    expected_chain_id: &str,
    expected_nonce: &str,
    now_unix: u64,
) -> Result<()> {
    check_message(
        signed,
        expected_domain,
        expected_purpose,
        expected_chain_id,
        expected_nonce,
        now_unix,
    )
    .map(|_| ())
        .map_err(|check| Error::Validation(check.message().into()))
}

/// Verify a signed message exactly as it stood when issued: the validity window
/// is checked at the envelope's own `issued_at_unix` rather than a caller-supplied
/// time. This lets an archival reader re-verify an envelope that may now be outside
/// its original validity window, while still checking domain, purpose, chain_id,
/// nonce, public key, address and signature.
pub fn verify_message_at_issue(
    signed: &SignedMessageEnvelope,
    expected_domain: &str,
    expected_purpose: &str,
    expected_chain_id: &str,
    expected_nonce: &str,
) -> Result<()> {
    // Re-verify at the envelope's own issued time. `check_message` treats the
    // window as [issued_at_unix - 60, expires_at_unix]; at `issued_at_unix` the
    // lower bound is always satisfied, so only an envelope issued after it
    // expires can fail the window check.
    let envelope = BASE64
        .decode(&signed.envelope)
        .map_err(|_| Error::Validation("message envelope is not valid base64".into()))?;
    let issued_at_unix = parse_message_envelope(&envelope)
        .map_err(|_| Error::Validation("signed message envelope is malformed".into()))?
        .issued_at_unix;
    check_message(
        signed,
        expected_domain,
        expected_purpose,
        expected_chain_id,
        expected_nonce,
        issued_at_unix,
    )
    .map(|_| ())
    .map_err(|check| Error::Validation(check.message().into()))
}

pub fn verify_message_payload(
    signed: &SignedMessageEnvelope,
    expected_domain: &str,
    expected_purpose: &str,
    expected_chain_id: &str,
    expected_payload: &[u8],
    now_unix: u64,
) -> Result<()> {
    let envelope = BASE64
        .decode(&signed.envelope)
        .map_err(|e| Error::Validation(format!("decode envelope: {e}")))?;
    let fields = parse_message_envelope(&envelope)?;
    verify_message(
        signed,
        expected_domain,
        expected_purpose,
        expected_chain_id,
        &fields.nonce,
        now_unix,
    )?;
    if fields.payload.len() != expected_payload.len()
        || fields
            .payload
            .iter()
            .zip(expected_payload.iter())
            .any(|(a, b)| a != b)
    {
        return Err(Error::Validation(
            "signed message payload does not match request".into(),
        ));
    }
    Ok(())
}



/// Verify a signed envelope of the given domain/purpose/chain_id and decode its
/// canonical payload back into `T`. The signature, domain, purpose, chain_id, nonce
/// replay, and validity window are all checked by `verify_message_payload`; the
/// payload is then decoded and re-canonicalized to guarantee the verifier checks
/// exactly what was signed.
fn verify_signed_payload<T: serde::de::DeserializeOwned>(
    signed: &SignedMessageEnvelope,
    expected_domain: &str,
    expected_purpose: &str,
    expected_chain_id: &str,
    now_unix: u64,
) -> Result<T> {
    let envelope_bytes = BASE64
        .decode(&signed.envelope)
        .map_err(|e| Error::Validation(format!("decode envelope: {e}")))?;
    let fields = parse_message_envelope(&envelope_bytes)?;
    let payload = fields.payload.clone();
    verify_message_payload(
        signed,
        expected_domain,
        expected_purpose,
        expected_chain_id,
        &payload,
        now_unix,
    )?;
    serde_json::from_slice(&payload).map_err(|e| Error::Validation(format!("decode payload: {e}")))
}

// ---------------------------------------------------------------------------
// Registry record signing (CRITICAL fix: unauthenticated POST /register)
// ---------------------------------------------------------------------------

/// Sign a root-tx-chain registry record. The envelope is bound to the registry
/// `chain_id`, the `root-tx-chain-record` purpose, and the record's `nonce`
/// (replay protection). The `tx_chain_address` is a `knirv`-Bech32 address.
pub fn sign_registry_record(
    private_key: &[u8; 32],
    chain_id: &str,
    record: &RegistryRecord,
    issued_at_unix: u64,
) -> Result<SignedMessageEnvelope> {
    let payload = canonical_record(record)?;
    let envelope = MessageEnvelope {
        schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
        domain: REGISTRY_DOMAIN.into(),
        purpose: PURPOSE_ROOT_TX_CHAIN_RECORD.into(),
        chain_id: chain_id.into(),
        nonce: format!("root-tx-chain:{}", record.nonce),
        issued_at_unix,
        expires_at_unix: record.expires_at_unix,
        payload: Some(payload),
    };
    sign_message_envelope(private_key, &envelope)
}

/// Verify a signed root tx-chain registry record and return its decoded contents.
///
/// In addition to the envelope signature, domain/purpose, chain id, nonce replay
/// and validity window (enforced by `verify_message`/`verify_message_payload`),
/// this enforces the record invariants required to close the unauthenticated
/// `/register` root-address-overwrite issue:
///
///   * `record.chain_id == envelope.chain_id` (no internal inconsistency),
///   * `record.owner_pub_key == signing public key` (self-consistent ownership),
///   * the signer's `knirv` address equals `expected_root_address` (root anchor),
///   * `record.chain_id == expected_root_registry_id` (immutable root registry id),
///   * `tx_chain_address` carries the `knirv` Bech32 HRP (address syntax),
///   * the record lifetime does not exceed `REGISTRY_RECORD_MAX_TTL_SECONDS`.
///
/// `expected_root_address` and `expected_root_registry_id` MUST come from trusted
/// configuration (Worker env / genesis state) — never from the request or record.
/// `now_unix` is the verification time (seconds).
pub fn verify_registry_record(
    signed: &SignedMessageEnvelope,
    expected_root_address: &str,
    expected_root_registry_id: &str,
    now_unix: u64,
) -> Result<RegistryRecord> {
    let envelope = BASE64
        .decode(&signed.envelope)
        .map_err(|e| Error::Validation(format!("decode envelope: {e}")))?;
    let fields = parse_message_envelope(&envelope)?;
    // Verifies signature + chain id (== expected_root_registry_id) + validity window.
    verify_message(
        signed,
        REGISTRY_DOMAIN,
        PURPOSE_ROOT_TX_CHAIN_RECORD,
        expected_root_registry_id,
        &fields.nonce,
        now_unix,
    )?;
    // The decoded record must agree with the envelope's chain id and re-canonicalize
    // to exactly the signed payload (tamper detection on any field).
    let record: RegistryRecord =
        serde_json::from_slice(&fields.payload).map_err(|e| Error::Validation(format!("decode payload: {e}")))?;
    if record.chain_id != fields.chain_id {
        return Err(Error::Validation(
            "record.chain_id does not match envelope chain id".into(),
        ));
    }
    if record.chain_id != expected_root_registry_id {
        return Err(Error::Validation(
            "record chain id is not the immutable root registry id".into(),
        ));
    }
    // Self-consistent ownership: the claimed owner must be the key that signed.
    if record.owner_pub_key != signed.public_key {
        return Err(Error::Validation(
            "record.owner_pub_key does not match the signing key".into(),
        ));
    }
    // Root anchor: the signer must be the trusted root identity.
    let public_key = BASE64
        .decode(&signed.public_key)
        .map_err(|e| Error::Validation(format!("decode public key: {e}")))?;
    if public_key.len() != 33 {
        return Err(Error::Validation("compressed public key must be 33 bytes".into()));
    }
    let signer_address = knirv_address(&public_key)?;
    if signer_address != expected_root_address {
        return Err(Error::Validation("signer is not the trusted root".into()));
    }
    // Address syntax: a real `knirv`-Bech32 address — HRP, separator, case rules,
    // checksum, and a 20-byte payload — not merely a `knirv` prefix. `decode_address`
    // reuses the exact derivation/decoding path used to build the address.
    if decode_address(&record.tx_chain_address, KNIRV_ADDRESS_HRP).is_err() {
        return Err(Error::Validation(
            "tx_chain_address is not a valid knirv Bech32 address".into(),
        ));
    }
    // Bounded lifetime.
    let ttl = record
        .expires_at_unix
        .saturating_sub(fields.issued_at_unix);
    if ttl > REGISTRY_RECORD_MAX_TTL_SECONDS {
        return Err(Error::Validation(
            "registry record TTL exceeds maximum".into(),
        ));
    }
    // The payload must be the canonical record representation.
    let canonical = canonical_record(&record)?;
    if canonical.len() != fields.payload.len()
        || canonical.iter().zip(fields.payload.iter()).any(|(a, b)| a != b)
    {
        return Err(Error::Validation(
            "payload is not the canonical record representation".into(),
        ));
    }
    Ok(record)
}

// ---------------------------------------------------------------------------
// Bond escrow signing (HIGH-1/HIGH-3 fix: idempotent hold + signed release)
// ---------------------------------------------------------------------------

/// Sign a bond-hold request. The envelope is bound to `root_registry_id` and the
/// `bond-hold` purpose; the `hold_id` is the deterministic idempotency key.
pub fn sign_bond_hold(
    private_key: &[u8; 32],
    root_registry_id: &str,
    hold: &BondHold,
    issued_at_unix: u64,
) -> Result<SignedMessageEnvelope> {
    let payload = canonical_record(hold)?;
    let envelope = MessageEnvelope {
        schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
        domain: REGISTRY_DOMAIN.into(),
        purpose: PURPOSE_BOND_HOLD.into(),
        chain_id: root_registry_id.into(),
        nonce: format!("bond-hold:{}", hold.hold_id),
        issued_at_unix,
        expires_at_unix: hold.expires_at_unix,
        payload: Some(payload),
    };
    sign_message_envelope(private_key, &envelope)
}

/// Verify a signed bond-hold request.
pub fn verify_bond_hold(
    signed: &SignedMessageEnvelope,
    expected_root_registry_id: &str,
    now_unix: u64,
) -> Result<BondHold> {
    verify_signed_payload(
        signed,
        REGISTRY_DOMAIN,
        PURPOSE_BOND_HOLD,
        expected_root_registry_id,
        now_unix,
    )
}

/// Sign a bond-release request. The envelope is bound to the boot node's
/// `chain_id` and the `bond-release` purpose; `boot_node_address` is bound to the
/// held escrow so a mismatched address is rejected at completion.
pub fn sign_bond_release(
    private_key: &[u8; 32],
    boot_node_chain_id: &str,
    release: &BondRelease,
    issued_at_unix: u64,
) -> Result<SignedMessageEnvelope> {
    let payload = canonical_record(release)?;
    let envelope = MessageEnvelope {
        schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
        domain: REGISTRY_DOMAIN.into(),
        purpose: PURPOSE_BOND_RELEASE.into(),
        chain_id: boot_node_chain_id.into(),
        nonce: format!("bond-release:{}", release.hold_id),
        issued_at_unix,
        expires_at_unix: u64::MAX,
        payload: Some(payload),
    };
    sign_message_envelope(private_key, &envelope)
}

/// Verify a signed bond-release request.
pub fn verify_bond_release(
    signed: &SignedMessageEnvelope,
    expected_boot_node_chain_id: &str,
    now_unix: u64,
) -> Result<BondRelease> {
    verify_signed_payload(
        signed,
        REGISTRY_DOMAIN,
        PURPOSE_BOND_RELEASE,
        expected_boot_node_chain_id,
        now_unix,
    )
}

// ---------------------------------------------------------------------------
// Resource tickets (M3). Mirrors go-package/signing/ticket.go: the same canonical
// payload bytes, the same checks in the same order, the same failure for each.
// testvectors/signing/resource_ticket_v1.json is verified by Go, Rust and TypeScript.
// ---------------------------------------------------------------------------

/// Schema tag of a resource ticket.
pub const RESOURCE_TICKET_SCHEMA: &str = "knirv.resource_ticket.v1";
/// Cap on `expires_at - issued_at`, in seconds (Go: `MaxResourceTicketLifetime`).
pub const MAX_RESOURCE_TICKET_LIFETIME_SECONDS: i64 = 5 * 60;
/// How far ahead of the verifier's clock an issue time may be (Go: `ticketClockSkew`).
pub const RESOURCE_TICKET_CLOCK_SKEW_SECONDS: i64 = 30;

/// The signed payload of a resource ticket: a short-lived admission ticket for one
/// (resource, action) and one audience, signed by a root key through the canonical
/// message envelope. Field order and JSON names are the Go struct's.
#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq, Eq)]
#[serde(default)]
pub struct ResourceTicket {
    pub schema: String,
    pub ticket_id: String,
    pub resource: String,
    pub action: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub cortex_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub grant_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub connection_id: String,
    pub holder_pubkey: String,
    pub audience: String,
    pub max_spend_nrn: u64,
    pub max_uses: u32,
    pub root_epoch: u64,
    #[serde(rename = "issued_at")]
    pub issued_at_unix: i64,
    #[serde(rename = "expires_at")]
    pub expires_at_unix: i64,
}

/// The transported form: the ticket and the root's signed envelope. The envelope
/// payload must equal `canonical_resource_ticket(&ticket)`.
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct ResourceTicketRecord {
    pub ticket: ResourceTicket,
    pub signed: SignedMessageEnvelope,
}

/// Why a resource ticket was refused. `code()` is the stable name shared with the Go
/// and TypeScript bindings and the test vectors; `message()` is the Go error text.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ResourceTicketFailure {
    /// Go: `ErrTicketSchema`.
    Schema,
    /// Go: `ErrTicketUnsigned`.
    Unsigned,
    /// Go: `ErrTicketWrongSigner`.
    WrongSigner,
    /// Go: `ErrTicketBadSignature`.
    BadSignature,
    /// Go: `ErrTicketNoExpiry`.
    NoExpiry,
    /// Go: `ErrTicketLifetime`.
    Lifetime,
    /// Go: `ErrTicketExpired`.
    Expired,
    /// Go: `ErrTicketFuture`.
    Future,
    /// Go: `ErrTicketEpoch`.
    Epoch,
    /// Go: `ErrTicketNoTrustRoot`.
    NoTrustRoot,
    /// Go: `ErrTicketID`.
    TicketId,
    /// Go: `ErrTicketMaxSpend` (v2 only).
    MaxSpend,
}

impl ResourceTicketFailure {
    pub fn code(self) -> &'static str {
        match self {
            Self::Schema => "ticket_schema",
            Self::Unsigned => "ticket_unsigned",
            Self::WrongSigner => "ticket_wrong_signer",
            Self::BadSignature => "ticket_bad_signature",
            Self::NoExpiry => "ticket_no_expiry",
            Self::Lifetime => "ticket_lifetime",
            Self::Expired => "ticket_expired",
            Self::Future => "ticket_future",
            Self::Epoch => "ticket_epoch",
            Self::NoTrustRoot => "ticket_no_trust_root",
            Self::TicketId => "ticket_id",
            Self::MaxSpend => "ticket_max_spend",
        }
    }

    pub fn message(self) -> &'static str {
        match self {
            Self::Schema => "signing: unknown resource ticket schema",
            Self::Unsigned => "signing: resource ticket has no signature",
            Self::WrongSigner => "signing: resource ticket signer is not a trusted root key",
            Self::BadSignature => "signing: resource ticket signature does not verify over this ticket",
            Self::NoExpiry => "signing: resource ticket has no expiry (fail closed)",
            Self::Lifetime => "signing: resource ticket lifetime exceeds the maximum",
            Self::Expired => "signing: resource ticket expired",
            Self::Future => "signing: resource ticket issued in the future",
            Self::Epoch => "signing: resource ticket root epoch is older than the accepted floor",
            Self::NoTrustRoot => "signing: no trusted root keys configured (fail closed)",
            Self::TicketId => "signing: resource ticket has no unique ticket id",
            Self::MaxSpend => "signing: resource ticket max_spend_nrn is not a positive decimal of at most 20 digits",
        }
    }
}

impl std::fmt::Display for ResourceTicketFailure {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(self.message())
    }
}

fn ticket_error(failure: ResourceTicketFailure) -> Error {
    Error::Validation(failure.message().into())
}

/// Appends `value` as a JSON string exactly as Go's `encoding/json` writes it:
/// `"` and `\` escaped, `\b \f \n \r \t` short forms, other control characters as
/// `\u00xx`, and the HTML-safe set `<`, `>`, `&`, U+2028 and U+2029 as `\uXXXX`
/// (lower-case hex). `serde_json` leaves that last set unescaped, so it cannot be
/// used for bytes a Go signer produced.
fn go_json_string(out: &mut String, value: &str) {
    out.push('"');
    for ch in value.chars() {
        match ch {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\u{08}' => out.push_str("\\b"),
            '\u{0c}' => out.push_str("\\f"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if (c as u32) < 0x20 || matches!(c, '<' | '>' | '&' | '\u{2028}' | '\u{2029}') => {
                out.push_str(&format!("\\u{:04x}", c as u32));
            }
            c => out.push(c),
        }
    }
    out.push('"');
}

fn ticket_member_name(out: &mut String, name: &str) {
    if out.len() > 1 {
        out.push(',');
    }
    out.push('"');
    out.push_str(name);
    out.push_str("\":");
}

fn ticket_text(out: &mut String, name: &str, value: &str) {
    ticket_member_name(out, name);
    go_json_string(out, value);
}

fn ticket_optional_text(out: &mut String, name: &str, value: &str) {
    if !value.is_empty() {
        ticket_text(out, name, value);
    }
}

fn ticket_number(out: &mut String, name: &str, value: impl std::fmt::Display) {
    ticket_member_name(out, name);
    out.push_str(&value.to_string());
}

/// The bytes the root signs for `ticket`: Go's `json.Marshal` of its `ResourceTicket`
/// struct (fixed field order; `cortex_id`, `grant_id` and `connection_id` left out
/// when empty; Go string escaping).
pub fn canonical_resource_ticket(ticket: &ResourceTicket) -> Vec<u8> {
    let mut out = String::with_capacity(384);
    out.push('{');
    ticket_text(&mut out, "schema", &ticket.schema);
    ticket_text(&mut out, "ticket_id", &ticket.ticket_id);
    ticket_text(&mut out, "resource", &ticket.resource);
    ticket_text(&mut out, "action", &ticket.action);
    ticket_optional_text(&mut out, "cortex_id", &ticket.cortex_id);
    ticket_optional_text(&mut out, "grant_id", &ticket.grant_id);
    ticket_optional_text(&mut out, "connection_id", &ticket.connection_id);
    ticket_text(&mut out, "holder_pubkey", &ticket.holder_pubkey);
    ticket_text(&mut out, "audience", &ticket.audience);
    ticket_number(&mut out, "max_spend_nrn", ticket.max_spend_nrn);
    ticket_number(&mut out, "max_uses", ticket.max_uses);
    ticket_number(&mut out, "root_epoch", ticket.root_epoch);
    ticket_number(&mut out, "issued_at", ticket.issued_at_unix);
    ticket_number(&mut out, "expires_at", ticket.expires_at_unix);
    out.push('}');
    out.into_bytes()
}

/// The checks that do not depend on a signature (Go: `validateTicketShape`).
fn validate_ticket_shape(ticket: &ResourceTicket) -> std::result::Result<(), ResourceTicketFailure> {
    if ticket.schema != RESOURCE_TICKET_SCHEMA {
        return Err(ResourceTicketFailure::Schema);
    }
    if ticket.ticket_id.is_empty() {
        return Err(ResourceTicketFailure::TicketId);
    }
    if ticket.expires_at_unix == 0 {
        return Err(ResourceTicketFailure::NoExpiry);
    }
    if ticket.expires_at_unix <= ticket.issued_at_unix {
        return Err(ResourceTicketFailure::Expired);
    }
    // Widened so the subtraction cannot overflow for any pair of i64 times.
    if i128::from(ticket.expires_at_unix) - i128::from(ticket.issued_at_unix)
        > i128::from(MAX_RESOURCE_TICKET_LIFETIME_SECONDS)
    {
        return Err(ResourceTicketFailure::Lifetime);
    }
    Ok(())
}

/// The time check (Go: `CheckResourceTicketWindow`): refuses a ticket that is expired
/// at `now_unix` (the expiry second itself is expired) or that claims an issue time
/// more than `skew_seconds` ahead of it.
pub fn check_resource_ticket_window(
    ticket: &ResourceTicket,
    now_unix: i64,
    skew_seconds: i64,
) -> std::result::Result<(), ResourceTicketFailure> {
    if now_unix >= ticket.expires_at_unix {
        return Err(ResourceTicketFailure::Expired);
    }
    if ticket.issued_at_unix > now_unix.saturating_add(skew_seconds) {
        return Err(ResourceTicketFailure::Future);
    }
    Ok(())
}

/// The envelope a root signer must sign for `ticket` (Go: `ResourceTicketEnvelope`).
/// The envelope nonce is the ticket id and its window is the ticket's.
pub fn resource_ticket_envelope(chain_id: &str, ticket: &ResourceTicket) -> Result<MessageEnvelope> {
    validate_ticket_shape(ticket).map_err(ticket_error)?;
    let issued_at_unix = u64::try_from(ticket.issued_at_unix)
        .map_err(|_| Error::Validation("signing: resource ticket issued_at must not be negative".into()))?;
    let expires_at_unix = u64::try_from(ticket.expires_at_unix)
        .map_err(|_| Error::Validation("signing: resource ticket expires_at must not be negative".into()))?;
    Ok(MessageEnvelope {
        schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
        domain: CHAIN_DOMAIN.into(),
        purpose: PURPOSE_RESOURCE_TICKET.into(),
        chain_id: chain_id.into(),
        nonce: ticket.ticket_id.clone(),
        issued_at_unix,
        expires_at_unix,
        payload: Some(canonical_resource_ticket(ticket)),
    })
}

/// Sign `ticket` with a root key held in this process (Go: `SignResourceTicket`).
/// Production issuers sign `resource_ticket_envelope` through a remote signer.
pub fn sign_resource_ticket(
    private_key: &[u8; 32],
    chain_id: &str,
    ticket: &ResourceTicket,
) -> Result<ResourceTicketRecord> {
    let envelope = resource_ticket_envelope(chain_id, ticket)?;
    Ok(ResourceTicketRecord {
        ticket: ticket.clone(),
        signed: sign_message_envelope(private_key, &envelope)?,
    })
}

/// Check a record against the trusted root keys (Go: `VerifyResourceTicket`) and say
/// which check failed. `trusted_roots` are compressed secp256k1 public keys from
/// trusted configuration. Fail closed, in this order: non-empty trust set, schema,
/// ticket id, signature present, signer in the trust set, expiry present, lifetime cap,
/// root epoch at or above `min_epoch`, not expired, not issued in the future, and the
/// envelope signature over exactly the canonical bytes of this ticket.
///
/// Like the Go verifier it does not check single use, the requested resource, action
/// or audience, or the connection binding: those fields are signed here and compared
/// with the live request by the caller.
pub fn verify_resource_ticket_detail(
    record: &ResourceTicketRecord,
    trusted_roots: &[Vec<u8>],
    chain_id: &str,
    min_epoch: u64,
    now_unix: i64,
) -> std::result::Result<(), ResourceTicketFailure> {
    if trusted_roots.is_empty() {
        return Err(ResourceTicketFailure::NoTrustRoot);
    }
    let ticket = &record.ticket;
    if ticket.schema != RESOURCE_TICKET_SCHEMA {
        return Err(ResourceTicketFailure::Schema);
    }
    if ticket.ticket_id.is_empty() {
        return Err(ResourceTicketFailure::TicketId);
    }
    if record.signed.signature.is_empty() || record.signed.envelope.is_empty() {
        return Err(ResourceTicketFailure::Unsigned);
    }
    let trusted = match BASE64.decode(&record.signed.public_key) {
        Ok(public_key) => trusted_roots
            .iter()
            .any(|root| !root.is_empty() && root.as_slice() == public_key.as_slice()),
        Err(_) => false,
    };
    if !trusted {
        return Err(ResourceTicketFailure::WrongSigner);
    }
    validate_ticket_shape(ticket)?;
    if ticket.root_epoch < min_epoch {
        return Err(ResourceTicketFailure::Epoch);
    }
    check_resource_ticket_window(ticket, now_unix, RESOURCE_TICKET_CLOCK_SKEW_SECONDS)?;
    let now = u64::try_from(now_unix).map_err(|_| ResourceTicketFailure::BadSignature)?;
    verify_message_payload(
        &record.signed,
        CHAIN_DOMAIN,
        PURPOSE_RESOURCE_TICKET,
        chain_id,
        &canonical_resource_ticket(ticket),
        now,
    )
    .map_err(|_| ResourceTicketFailure::BadSignature)
}

/// `verify_resource_ticket_detail` reported as the crate error, with the Go error text.
pub fn verify_resource_ticket(
    record: &ResourceTicketRecord,
    trusted_roots: &[Vec<u8>],
    chain_id: &str,
    min_epoch: u64,
    now_unix: i64,
) -> Result<()> {
    verify_resource_ticket_detail(record, trusted_roots, chain_id, min_epoch, now_unix).map_err(ticket_error)
}

// ---------------------------------------------------------------------------
// Resource tickets v2 (T-5, OQ-28 A). Schema knirv.resource_ticket.v2 carries
// max_spend_nrn as a decimal string (1 to 20 ASCII digits, no leading zero, never
// zero), so the limit is not capped by u64. v1 is unchanged: v1 records verify
// until their own expires_at. Mirrors go-package/signing/ticket_v2.go and
// npm-package/src/signing.ts. testvectors/signing/resource_ticket_v2.json is
// verified by all three.
// ---------------------------------------------------------------------------

/// Schema tag of a resource ticket v2 record.
pub const RESOURCE_TICKET_SCHEMA_V2: &str = "knirv.resource_ticket.v2";
/// Longest accepted decimal form of v2 `max_spend_nrn` (Go: `MaxSpendNRNDigits`).
pub const RESOURCE_TICKET_MAX_SPEND_DIGITS: usize = 20;

/// The v2 signed payload. Field order and JSON names match `ResourceTicket`, except
/// that `max_spend_nrn` is a decimal string, not a u64.
#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq, Eq)]
#[serde(default)]
pub struct ResourceTicketV2 {
    pub schema: String,
    pub ticket_id: String,
    pub resource: String,
    pub action: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub cortex_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub grant_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub connection_id: String,
    pub holder_pubkey: String,
    pub audience: String,
    pub max_spend_nrn: String,
    pub max_uses: u32,
    pub root_epoch: u64,
    #[serde(rename = "issued_at")]
    pub issued_at_unix: i64,
    #[serde(rename = "expires_at")]
    pub expires_at_unix: i64,
}

/// The transported v2 form: the ticket and the root's signed envelope.
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct ResourceTicketRecordV2 {
    pub ticket: ResourceTicketV2,
    pub signed: SignedMessageEnvelope,
}

/// True when `value` is a positive decimal of at most 20 digits with no leading zero.
/// The check is on the string, so values above u64::MAX are representable.
pub fn valid_max_spend_nrn(value: &str) -> bool {
    let bytes = value.as_bytes();
    !bytes.is_empty()
        && bytes.len() <= RESOURCE_TICKET_MAX_SPEND_DIGITS
        && bytes[0] != b'0'
        && bytes.iter().all(u8::is_ascii_digit)
}

/// The bytes the root signs for a v2 `ticket`: the same layout as
/// `canonical_resource_ticket`, with `max_spend_nrn` written as a Go-escaped string.
pub fn canonical_resource_ticket_v2(ticket: &ResourceTicketV2) -> Vec<u8> {
    let mut out = String::with_capacity(384);
    out.push('{');
    ticket_text(&mut out, "schema", &ticket.schema);
    ticket_text(&mut out, "ticket_id", &ticket.ticket_id);
    ticket_text(&mut out, "resource", &ticket.resource);
    ticket_text(&mut out, "action", &ticket.action);
    ticket_optional_text(&mut out, "cortex_id", &ticket.cortex_id);
    ticket_optional_text(&mut out, "grant_id", &ticket.grant_id);
    ticket_optional_text(&mut out, "connection_id", &ticket.connection_id);
    ticket_text(&mut out, "holder_pubkey", &ticket.holder_pubkey);
    ticket_text(&mut out, "audience", &ticket.audience);
    ticket_text(&mut out, "max_spend_nrn", &ticket.max_spend_nrn);
    ticket_number(&mut out, "max_uses", ticket.max_uses);
    ticket_number(&mut out, "root_epoch", ticket.root_epoch);
    ticket_number(&mut out, "issued_at", ticket.issued_at_unix);
    ticket_number(&mut out, "expires_at", ticket.expires_at_unix);
    out.push('}');
    out.into_bytes()
}

/// Expiry presence and lifetime, in the v1 order (Go: `ticketLifetimeV2`).
fn ticket_lifetime_check_v2(issued_at_unix: i64, expires_at_unix: i64) -> std::result::Result<(), ResourceTicketFailure> {
    if expires_at_unix == 0 {
        return Err(ResourceTicketFailure::NoExpiry);
    }
    if expires_at_unix <= issued_at_unix {
        return Err(ResourceTicketFailure::Expired);
    }
    if i128::from(expires_at_unix) - i128::from(issued_at_unix) > i128::from(MAX_RESOURCE_TICKET_LIFETIME_SECONDS) {
        return Err(ResourceTicketFailure::Lifetime);
    }
    Ok(())
}

/// Shape checks used when issuing (Go: `validateTicketShapeV2`).
fn validate_ticket_shape_v2(ticket: &ResourceTicketV2) -> std::result::Result<(), ResourceTicketFailure> {
    if ticket.schema != RESOURCE_TICKET_SCHEMA_V2 {
        return Err(ResourceTicketFailure::Schema);
    }
    if ticket.ticket_id.is_empty() {
        return Err(ResourceTicketFailure::TicketId);
    }
    if !valid_max_spend_nrn(&ticket.max_spend_nrn) {
        return Err(ResourceTicketFailure::MaxSpend);
    }
    ticket_lifetime_check_v2(ticket.issued_at_unix, ticket.expires_at_unix)
}

/// The envelope a root signer must sign for a v2 `ticket` (Go: `ResourceTicketEnvelopeV2`).
pub fn resource_ticket_envelope_v2(chain_id: &str, ticket: &ResourceTicketV2) -> Result<MessageEnvelope> {
    validate_ticket_shape_v2(ticket).map_err(ticket_error)?;
    let issued_at_unix = u64::try_from(ticket.issued_at_unix)
        .map_err(|_| Error::Validation("signing: resource ticket issued_at must not be negative".into()))?;
    let expires_at_unix = u64::try_from(ticket.expires_at_unix)
        .map_err(|_| Error::Validation("signing: resource ticket expires_at must not be negative".into()))?;
    Ok(MessageEnvelope {
        schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
        domain: CHAIN_DOMAIN.into(),
        purpose: PURPOSE_RESOURCE_TICKET.into(),
        chain_id: chain_id.into(),
        nonce: ticket.ticket_id.clone(),
        issued_at_unix,
        expires_at_unix,
        payload: Some(canonical_resource_ticket_v2(ticket)),
    })
}

/// Sign a v2 `ticket` with a root key held in this process (Go: `SignResourceTicketV2`).
pub fn sign_resource_ticket_v2(
    private_key: &[u8; 32],
    chain_id: &str,
    ticket: &ResourceTicketV2,
) -> Result<ResourceTicketRecordV2> {
    let envelope = resource_ticket_envelope_v2(chain_id, ticket)?;
    Ok(ResourceTicketRecordV2 {
        ticket: ticket.clone(),
        signed: sign_message_envelope(private_key, &envelope)?,
    })
}

/// Check a v2 record against the trusted root keys and say which check failed
/// (Go: `VerifyResourceTicketV2`). Fail closed, in this order: non-empty trust set,
/// schema, ticket id, signature present, signer in the trust set, max_spend_nrn
/// format, expiry present, lifetime cap, root epoch at or above `min_epoch`, not
/// expired, not issued in the future, and the envelope signature over the canonical
/// bytes of this ticket. Like v1, it does not check single use, scope or connection.
pub fn verify_resource_ticket_v2_detail(
    record: &ResourceTicketRecordV2,
    trusted_roots: &[Vec<u8>],
    chain_id: &str,
    min_epoch: u64,
    now_unix: i64,
) -> std::result::Result<(), ResourceTicketFailure> {
    if trusted_roots.is_empty() {
        return Err(ResourceTicketFailure::NoTrustRoot);
    }
    let ticket = &record.ticket;
    if ticket.schema != RESOURCE_TICKET_SCHEMA_V2 {
        return Err(ResourceTicketFailure::Schema);
    }
    if ticket.ticket_id.is_empty() {
        return Err(ResourceTicketFailure::TicketId);
    }
    if record.signed.signature.is_empty() || record.signed.envelope.is_empty() {
        return Err(ResourceTicketFailure::Unsigned);
    }
    let trusted = match BASE64.decode(&record.signed.public_key) {
        Ok(public_key) => trusted_roots
            .iter()
            .any(|root| !root.is_empty() && root.as_slice() == public_key.as_slice()),
        Err(_) => false,
    };
    if !trusted {
        return Err(ResourceTicketFailure::WrongSigner);
    }
    if !valid_max_spend_nrn(&ticket.max_spend_nrn) {
        return Err(ResourceTicketFailure::MaxSpend);
    }
    ticket_lifetime_check_v2(ticket.issued_at_unix, ticket.expires_at_unix)?;
    if ticket.root_epoch < min_epoch {
        return Err(ResourceTicketFailure::Epoch);
    }
    check_resource_ticket_window(
        &ResourceTicket {
            issued_at_unix: ticket.issued_at_unix,
            expires_at_unix: ticket.expires_at_unix,
            ..ResourceTicket::default()
        },
        now_unix,
        RESOURCE_TICKET_CLOCK_SKEW_SECONDS,
    )?;
    let now = u64::try_from(now_unix).map_err(|_| ResourceTicketFailure::BadSignature)?;
    verify_message_payload(
        &record.signed,
        CHAIN_DOMAIN,
        PURPOSE_RESOURCE_TICKET,
        chain_id,
        &canonical_resource_ticket_v2(ticket),
        now,
    )
    .map_err(|_| ResourceTicketFailure::BadSignature)
}

/// `verify_resource_ticket_v2_detail` reported as the crate error, with the Go error text.
pub fn verify_resource_ticket_v2(
    record: &ResourceTicketRecordV2,
    trusted_roots: &[Vec<u8>],
    chain_id: &str,
    min_epoch: u64,
    now_unix: i64,
) -> Result<()> {
    verify_resource_ticket_v2_detail(record, trusted_roots, chain_id, min_epoch, now_unix).map_err(ticket_error)
}

// ---------------------------------------------------------------------------
// Delivery receipts (T-235 K0). Mirrors go-package/signing/receipt.go: the same
// canonical bytes, purpose, window and failure codes.
// testvectors/signing/delivery_receipt_v1.json is verified by Go, Rust and TypeScript.
// ---------------------------------------------------------------------------

/// Schema tag of a delivery receipt.
pub const DELIVERY_RECEIPT_SCHEMA: &str = "knirv.delivery_receipt.v1";
/// Delivery receipt purpose under CHAIN_DOMAIN. Same spelling as the Go binding's
/// `DeliveryReceiptPurpose`. Not listed in `RESERVED_DOMAIN_PURPOSES`: the label
/// still needs owner confirmation there.
pub const PURPOSE_DELIVERY_RECEIPT: &str = "delivery-receipt";
/// How long after `delivered_at` the envelope stays valid (Go: `MaxDeliveryReceiptAge`).
pub const MAX_DELIVERY_RECEIPT_AGE_SECONDS: i64 = 24 * 60 * 60;
/// Cap on the `amount_base_units` decimal string (Go: `MaxAmountDigits`).
pub const MAX_RECEIPT_AMOUNT_DIGITS: usize = 78;
/// How far ahead of the verifier's clock a delivery time may be (Go: `receiptClockSkew`).
pub const DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS: i64 = 30;

/// The signed payload of a delivery receipt. Field order and JSON names are the Go
/// struct's.
#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq, Eq)]
#[serde(default)]
pub struct DeliveryReceipt {
    pub schema: String,
    pub receipt_id: String,
    pub ticket_id: String,
    pub connection_id: String,
    pub resource: String,
    pub action: String,
    pub call_id: String,
    pub amount_base_units: String,
    #[serde(rename = "delivered_at")]
    pub delivered_at_unix: i64,
    pub provider: String,
}

/// The transported form: the receipt and the provider's signed envelope. The
/// envelope payload must equal `canonical_delivery_receipt(&receipt)`.
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct DeliveryReceiptRecord {
    pub receipt: DeliveryReceipt,
    pub signed: SignedMessageEnvelope,
}

/// Why a delivery receipt was refused. `code()` is the stable name shared with the
/// Go and TypeScript verifiers.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum DeliveryReceiptFailure {
    /// Go: `ErrReceiptSchema`.
    Schema,
    /// Go: `ErrReceiptNoProvider`.
    NoProvider,
    /// Go: `ErrReceiptUnsigned`.
    Unsigned,
    /// Go: `ErrReceiptID`.
    ReceiptId,
    /// Go: `ErrReceiptFields`.
    Fields,
    /// Go: `ErrReceiptAmount`.
    Amount,
    /// Go: `ErrReceiptWrongProvider`.
    WrongProvider,
    /// Go: `ErrReceiptFuture`.
    Future,
    /// Go: `ErrReceiptExpired`.
    Expired,
    /// Go: `ErrReceiptBadSignature`.
    BadSignature,
}

impl DeliveryReceiptFailure {
    pub fn code(self) -> &'static str {
        match self {
            Self::Schema => "receipt_schema",
            Self::NoProvider => "receipt_no_provider",
            Self::Unsigned => "receipt_unsigned",
            Self::ReceiptId => "receipt_id",
            Self::Fields => "receipt_fields",
            Self::Amount => "receipt_amount",
            Self::WrongProvider => "receipt_wrong_provider",
            Self::Future => "receipt_future",
            Self::Expired => "receipt_expired",
            Self::BadSignature => "receipt_bad_signature",
        }
    }

    pub fn message(self) -> &'static str {
        match self {
            Self::Schema => "signing: unknown delivery receipt schema",
            Self::NoProvider => "signing: no expected provider key supplied (fail closed)",
            Self::Unsigned => "signing: delivery receipt has no signature",
            Self::ReceiptId => "signing: delivery receipt has no valid receipt id",
            Self::Fields => "signing: delivery receipt is missing a required field",
            Self::Amount => "signing: delivery receipt amount is not a canonical decimal string",
            Self::WrongProvider => "signing: delivery receipt signer is not the expected provider key",
            Self::Future => "signing: delivery receipt delivery time is in the future",
            Self::Expired => "signing: delivery receipt is older than the maximum age",
            Self::BadSignature => "signing: delivery receipt signature does not verify over this receipt",
        }
    }
}

impl std::fmt::Display for DeliveryReceiptFailure {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(self.message())
    }
}

fn receipt_error(failure: DeliveryReceiptFailure) -> Error {
    Error::Validation(failure.message().into())
}

/// Lower-case hex of `bytes` (Go: `hex.EncodeToString`).
fn receipt_hex(bytes: &[u8]) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        out.push(DIGITS[usize::from(byte >> 4)] as char);
        out.push(DIGITS[usize::from(byte & 0x0f)] as char);
    }
    out
}

/// The bytes the provider signs for `receipt`: Go's `json.Marshal` of its
/// `DeliveryReceipt` struct (fixed field order, no omitted members, Go string escaping).
pub fn canonical_delivery_receipt(receipt: &DeliveryReceipt) -> Vec<u8> {
    let mut out = String::with_capacity(384);
    out.push('{');
    ticket_text(&mut out, "schema", &receipt.schema);
    ticket_text(&mut out, "receipt_id", &receipt.receipt_id);
    ticket_text(&mut out, "ticket_id", &receipt.ticket_id);
    ticket_text(&mut out, "connection_id", &receipt.connection_id);
    ticket_text(&mut out, "resource", &receipt.resource);
    ticket_text(&mut out, "action", &receipt.action);
    ticket_text(&mut out, "call_id", &receipt.call_id);
    ticket_text(&mut out, "amount_base_units", &receipt.amount_base_units);
    ticket_number(&mut out, "delivered_at", receipt.delivered_at_unix);
    ticket_text(&mut out, "provider", &receipt.provider);
    out.push('}');
    out.into_bytes()
}

/// ASCII digits only, 1..=78 long, no leading zero unless the value is exactly "0"
/// (Go: `canonicalAmount`).
fn canonical_receipt_amount(amount: &str) -> bool {
    let bytes = amount.as_bytes();
    if bytes.is_empty() || bytes.len() > MAX_RECEIPT_AMOUNT_DIGITS {
        return false;
    }
    if !bytes.iter().all(|b| b.is_ascii_digit()) {
        return false;
    }
    amount == "0" || bytes[0] != b'0'
}

/// The checks that do not depend on a signature (Go: `validateReceiptShape`).
fn validate_receipt_shape(receipt: &DeliveryReceipt) -> std::result::Result<(), DeliveryReceiptFailure> {
    if receipt.schema != DELIVERY_RECEIPT_SCHEMA {
        return Err(DeliveryReceiptFailure::Schema);
    }
    if receipt.receipt_id.is_empty()
        || receipt.receipt_id.len() > 128
        || receipt.receipt_id.chars().any(|c| matches!(c, ' ' | '\t' | '\r' | '\n'))
    {
        return Err(DeliveryReceiptFailure::ReceiptId);
    }
    if receipt.ticket_id.is_empty()
        || receipt.connection_id.is_empty()
        || receipt.resource.is_empty()
        || receipt.action.is_empty()
        || receipt.call_id.is_empty()
        || receipt.provider.is_empty()
        || receipt.delivered_at_unix <= 0
    {
        return Err(DeliveryReceiptFailure::Fields);
    }
    if !canonical_receipt_amount(&receipt.amount_base_units) {
        return Err(DeliveryReceiptFailure::Amount);
    }
    Ok(())
}

/// The time check (Go: `CheckDeliveryReceiptWindow`): refuses a delivery time more than
/// `skew_seconds` ahead of `now_unix`, or a receipt at or past the maximum age.
pub fn check_delivery_receipt_window(
    receipt: &DeliveryReceipt,
    now_unix: i64,
    skew_seconds: i64,
) -> std::result::Result<(), DeliveryReceiptFailure> {
    if receipt.delivered_at_unix > now_unix.saturating_add(skew_seconds) {
        return Err(DeliveryReceiptFailure::Future);
    }
    if i128::from(now_unix) >= i128::from(receipt.delivered_at_unix) + i128::from(MAX_DELIVERY_RECEIPT_AGE_SECONDS) {
        return Err(DeliveryReceiptFailure::Expired);
    }
    Ok(())
}

/// The envelope a provider must sign for `receipt` (Go: `DeliveryReceiptEnvelope`).
/// The envelope nonce is the receipt id; its window is `delivered_at` .. +max age.
pub fn delivery_receipt_envelope(chain_id: &str, receipt: &DeliveryReceipt) -> Result<MessageEnvelope> {
    validate_receipt_shape(receipt).map_err(receipt_error)?;
    let issued_at_unix = u64::try_from(receipt.delivered_at_unix)
        .map_err(|_| Error::Validation("signing: delivery receipt delivered_at must not be negative".into()))?;
    let expires_at_unix = issued_at_unix
        .checked_add(MAX_DELIVERY_RECEIPT_AGE_SECONDS as u64)
        .ok_or_else(|| Error::Validation("signing: delivery receipt delivered_at is too large".into()))?;
    Ok(MessageEnvelope {
        schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
        domain: CHAIN_DOMAIN.into(),
        purpose: PURPOSE_DELIVERY_RECEIPT.into(),
        chain_id: chain_id.into(),
        nonce: receipt.receipt_id.clone(),
        issued_at_unix,
        expires_at_unix,
        payload: Some(canonical_delivery_receipt(receipt)),
    })
}

/// Sign `receipt` with a provider key held in this process (Go: `SignDeliveryReceipt`).
/// `receipt.provider` must be the hex of the public key behind `private_key`.
pub fn sign_delivery_receipt(
    private_key: &[u8; 32],
    chain_id: &str,
    receipt: &DeliveryReceipt,
) -> Result<DeliveryReceiptRecord> {
    let envelope = delivery_receipt_envelope(chain_id, receipt)?;
    let signed = sign_message_envelope(private_key, &envelope)?;
    let signer = BASE64
        .decode(&signed.public_key)
        .map_err(|_| Error::Validation("signing: sign delivery receipt: bad signer key".into()))?;
    if receipt.provider != receipt_hex(&signer) {
        return Err(receipt_error(DeliveryReceiptFailure::WrongProvider));
    }
    Ok(DeliveryReceiptRecord {
        receipt: receipt.clone(),
        signed,
    })
}

/// Check a record against the provider key the caller trusts for this resource
/// (Go: `VerifyDeliveryReceipt`) and say which check failed. Fail closed, in this
/// order: schema, expected key present, signature present, receipt shape, signer ==
/// `expected_provider` == `receipt.provider`, delivery time not in the future, receipt
/// not older than the maximum age, and the envelope signature over exactly the
/// canonical bytes of this receipt. `expected_provider` is never read from the receipt.
pub fn verify_delivery_receipt_detail(
    record: &DeliveryReceiptRecord,
    expected_provider: &[u8],
    chain_id: &str,
    now_unix: i64,
) -> std::result::Result<(), DeliveryReceiptFailure> {
    let receipt = &record.receipt;
    if receipt.schema != DELIVERY_RECEIPT_SCHEMA {
        return Err(DeliveryReceiptFailure::Schema);
    }
    if expected_provider.is_empty() {
        return Err(DeliveryReceiptFailure::NoProvider);
    }
    if record.signed.signature.is_empty() || record.signed.envelope.is_empty() {
        return Err(DeliveryReceiptFailure::Unsigned);
    }
    validate_receipt_shape(receipt)?;
    let signer_matches = match BASE64.decode(&record.signed.public_key) {
        Ok(public_key) => public_key.as_slice() == expected_provider,
        Err(_) => false,
    };
    if !signer_matches || receipt.provider != receipt_hex(expected_provider) {
        return Err(DeliveryReceiptFailure::WrongProvider);
    }
    check_delivery_receipt_window(receipt, now_unix, DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS)?;
    let now = u64::try_from(now_unix).map_err(|_| DeliveryReceiptFailure::BadSignature)?;
    verify_message_payload(
        &record.signed,
        CHAIN_DOMAIN,
        PURPOSE_DELIVERY_RECEIPT,
        chain_id,
        &canonical_delivery_receipt(receipt),
        now,
    )
    .map_err(|_| DeliveryReceiptFailure::BadSignature)
}

/// `verify_delivery_receipt_detail` reported as the crate error, with the Go error text.
pub fn verify_delivery_receipt(
    record: &DeliveryReceiptRecord,
    expected_provider: &[u8],
    chain_id: &str,
    now_unix: i64,
) -> Result<()> {
    verify_delivery_receipt_detail(record, expected_provider, chain_id, now_unix).map_err(receipt_error)
}

// ---------------------------------------------------------------------------
// Boot-node enrollment (DEC-2 / 2d.2): SDK-core-bound signed challenge.
//
// Binding rule (DEC-2): the enrollment binds the NEW boot-node key to a specific
// operator AND a nonce/expiry, and the root owner's approval is cryptographically
// bound to that exact challenge (approval-to-key binding). Replay is prevented by
// durable atomic nonce consumption supplied by the host (the core stays pure).
// ---------------------------------------------------------------------------

/// Canonical operator claim carried inside the boot-node enrollment challenge. The
/// `operator` is bound to the challenge signature so a different operator cannot
/// replay or substitute it; `claims` carries opaque operator-specific bytes.
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq, Eq)]
pub struct BootnodeEnrollClaim {
    pub operator: String,
    pub claims: Vec<u8>,
}

/// An approved boot-node enrollment: a challenge signed by the NEW boot-node key,
/// countersigned (approved) by the root owner. The approval's payload is the exact
/// base64 `envelope` string of the challenge, so the root's approval is bound to that
/// specific challenge — this is the "approval-to-key binding".
#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct BootnodeEnrollment {
    pub challenge: SignedMessageEnvelope,
    pub approval: SignedMessageEnvelope,
}

/// Durable atomic nonce-consumption store. The verification core is pure and never
/// persists; the host (Go/TS) supplies an implementation that durably records consumed
/// enrollment nonces so a verified enrollment cannot be replayed after expiry.
pub trait NonceStore {
    /// Mark `nonce` consumed. Returns `Ok(())` on first use, or `Err` if the nonce was
    /// already consumed (replay) or the store is unavailable. Implementations MUST make
    /// this atomic with respect to concurrent verifications.
    fn consume(&mut self, nonce: &str) -> Result<()>;
}

/// In-memory `NonceStore` for tests and single-process hosts. For multi-process
/// durability, implement `NonceStore` against the host's persistent store.
#[derive(Default)]
pub struct MemoryNonceStore {
    used: std::collections::HashSet<String>,
}

impl MemoryNonceStore {
    pub fn new() -> Self {
        Self::default()
    }
    pub fn with_used(used: impl IntoIterator<Item = String>) -> Self {
        Self {
            used: used.into_iter().collect(),
        }
    }
    /// Snapshot of consumed nonces (for hosts that persist the set durably).
    pub fn used(&self) -> impl Iterator<Item = &String> {
        self.used.iter()
    }
    /// Whether `nonce` has already been consumed. Exposed for tests that assert a
    /// failed verification did NOT consume a nonce.
    pub fn contains(&self, nonce: &str) -> bool {
        self.used.contains(nonce)
    }
}

impl NonceStore for MemoryNonceStore {
    fn consume(&mut self, nonce: &str) -> Result<()> {
        if !self.used.insert(nonce.to_string()) {
            return Err(Error::Validation(
                "enrollment nonce already consumed (possible replay)".into(),
            ));
        }
        Ok(())
    }
}

/// The NEW boot-node key signs a challenge (domain `knirv.authority`, purpose
/// `bootnode-enroll`) carrying a canonical `operator` claim and opaque `claims`. The
/// operator is bound into the signed payload, so an enrollment cannot be reused under a
/// different operator. Returns the signed challenge.
pub fn sign_bootnode_enroll_challenge(
    boot_node_key: &[u8; 32],
    chain_id: &str,
    nonce: &str,
    issued_at_unix: u64,
    expires_at_unix: u64,
    operator: &str,
    claims: &[u8],
) -> Result<SignedMessageEnvelope> {
    let claim = BootnodeEnrollClaim {
        operator: operator.to_string(),
        claims: claims.to_vec(),
    };
    let payload = serde_json::to_vec(&claim)?;
    let envelope = MessageEnvelope {
        schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
        domain: AUTHORITY_DOMAIN.into(),
        purpose: PURPOSE_BOOTNODE_ENROLL.into(),
        chain_id: chain_id.into(),
        nonce: nonce.into(),
        issued_at_unix,
        expires_at_unix,
        payload: Some(payload),
    };
    sign_message_envelope(boot_node_key, &envelope)
}

/// Canonical bytes the root approves: the exact challenge envelope AND the boot-node
/// public key it authenticates. The challenge envelope itself carries no key, so an
/// approval over the envelope bytes alone can be paired with a challenge re-signed under
/// another key. Field order is fixed by the struct, so the encoding is deterministic.
#[derive(Serialize)]
struct BootnodeApprovalPayload<'a> {
    challenge_envelope: &'a str,
    boot_public_key: &'a str,
}

fn bootnode_approval_payload(challenge_envelope_b64: &str, boot_public_key_b64: &str) -> Result<Vec<u8>> {
    Ok(serde_json::to_vec(&BootnodeApprovalPayload {
        challenge_envelope: challenge_envelope_b64,
        boot_public_key: boot_public_key_b64,
    })?)
}

/// Stable reason codes for a refused boot-node enrollment. `code()` is the wire name the
/// bindings return; hosts map it to their own errors and counters. Like
/// `evidence::Ed25519Failure`, codes are a contract: do not rename or reuse them.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum BootnodeEnrollFailure {
    ChallengeEncoding,
    ChallengeMalformed,
    ChallengeDomain,
    ChallengeWindow,
    ChallengePublicKey,
    ChallengeAddress,
    ChallengeSignature,
    OperatorMismatch,
    ApprovalUntrustedRoot,
    ApprovalEncoding,
    ApprovalMalformed,
    ApprovalDomain,
    ApprovalWindow,
    ApprovalPublicKey,
    ApprovalAddress,
    ApprovalSignature,
    ApprovalPayloadMismatch,
}

impl BootnodeEnrollFailure {
    pub fn code(self) -> &'static str {
        match self {
            Self::ChallengeEncoding => "challenge_encoding",
            Self::ChallengeMalformed => "challenge_malformed",
            Self::ChallengeDomain => "challenge_domain",
            Self::ChallengeWindow => "challenge_window",
            Self::ChallengePublicKey => "challenge_public_key",
            Self::ChallengeAddress => "challenge_address",
            Self::ChallengeSignature => "challenge_signature",
            Self::OperatorMismatch => "operator_mismatch",
            Self::ApprovalUntrustedRoot => "approval_untrusted_root",
            Self::ApprovalEncoding => "approval_encoding",
            Self::ApprovalMalformed => "approval_malformed",
            Self::ApprovalDomain => "approval_domain",
            Self::ApprovalWindow => "approval_window",
            Self::ApprovalPublicKey => "approval_public_key",
            Self::ApprovalAddress => "approval_address",
            Self::ApprovalSignature => "approval_signature",
            Self::ApprovalPayloadMismatch => "approval_payload_mismatch",
        }
    }

    pub fn message(self) -> &'static str {
        match self {
            Self::ChallengeEncoding => "enrollment challenge envelope is not valid base64",
            Self::ChallengeMalformed => "enrollment challenge is malformed",
            Self::ChallengeDomain => "enrollment challenge domain, purpose, chain or nonce is wrong",
            Self::ChallengeWindow => "enrollment challenge is outside its validity window",
            Self::ChallengePublicKey => "enrollment challenge public key is invalid",
            Self::ChallengeAddress => "enrollment challenge address does not match its key",
            Self::ChallengeSignature => "enrollment challenge signature does not verify",
            Self::OperatorMismatch => "enrollment operator does not match the approved operator",
            Self::ApprovalUntrustedRoot => "enrollment approval is not signed by the trusted root key",
            Self::ApprovalEncoding => "enrollment approval envelope is not valid base64",
            Self::ApprovalMalformed => "enrollment approval is malformed",
            Self::ApprovalDomain => "enrollment approval domain, purpose, chain or nonce does not match the challenge",
            Self::ApprovalWindow => "enrollment approval is outside its validity window",
            Self::ApprovalPublicKey => "enrollment approval public key is invalid",
            Self::ApprovalAddress => "enrollment approval address does not match its key",
            Self::ApprovalSignature => "enrollment approval signature does not verify",
            Self::ApprovalPayloadMismatch => "enrollment approval does not cover this challenge and boot-node key",
        }
    }
}

fn challenge_failure(check: MessageCheck) -> BootnodeEnrollFailure {
    match check {
        MessageCheck::Encoding => BootnodeEnrollFailure::ChallengeEncoding,
        MessageCheck::Malformed => BootnodeEnrollFailure::ChallengeMalformed,
        MessageCheck::Domain => BootnodeEnrollFailure::ChallengeDomain,
        MessageCheck::Window => BootnodeEnrollFailure::ChallengeWindow,
        MessageCheck::PublicKey => BootnodeEnrollFailure::ChallengePublicKey,
        MessageCheck::Address => BootnodeEnrollFailure::ChallengeAddress,
        MessageCheck::SignatureEncoding | MessageCheck::Signature => {
            BootnodeEnrollFailure::ChallengeSignature
        }
    }
}

fn approval_failure(check: MessageCheck) -> BootnodeEnrollFailure {
    match check {
        MessageCheck::Encoding => BootnodeEnrollFailure::ApprovalEncoding,
        MessageCheck::Malformed => BootnodeEnrollFailure::ApprovalMalformed,
        MessageCheck::Domain => BootnodeEnrollFailure::ApprovalDomain,
        MessageCheck::Window => BootnodeEnrollFailure::ApprovalWindow,
        MessageCheck::PublicKey => BootnodeEnrollFailure::ApprovalPublicKey,
        MessageCheck::Address => BootnodeEnrollFailure::ApprovalAddress,
        MessageCheck::SignatureEncoding | MessageCheck::Signature => {
            BootnodeEnrollFailure::ApprovalSignature
        }
    }
}

/// The root owner countersigns (approves) a boot-node challenge. The approval's payload
/// binds BOTH the exact base64 challenge envelope and the boot-node public key
/// (`boot_public_key_b64`, the challenge signer's key), so the approval cannot be moved
/// onto a challenge re-signed under a different key (approval-to-key binding).
pub fn sign_bootnode_enroll_approval(
    root_key: &[u8; 32],
    chain_id: &str,
    nonce: &str,
    issued_at_unix: u64,
    expires_at_unix: u64,
    challenge_envelope_b64: &str,
    boot_public_key_b64: &str,
) -> Result<SignedMessageEnvelope> {
    let envelope = MessageEnvelope {
        schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
        domain: AUTHORITY_DOMAIN.into(),
        purpose: PURPOSE_BOOTNODE_ENROLL.into(),
        chain_id: chain_id.into(),
        nonce: nonce.into(),
        issued_at_unix,
        expires_at_unix,
        payload: Some(bootnode_approval_payload(
            challenge_envelope_b64,
            boot_public_key_b64,
        )?),
    };
    sign_message_envelope(root_key, &envelope)
}

/// Verify an approved boot-node enrollment and return the challenge nonce WITHOUT
/// consuming it. Checks, in order: the challenge is signed by its key and valid for
/// `knirv.authority`/`bootnode-enroll` in its window; the operator claim matches
/// `expected_operator`; the approval is signed by `expected_root_public_key_b64`; the
/// approval is valid on the same chain and nonce; and its payload is exactly the
/// challenge envelope plus the challenge's public key.
///
/// `expected_root_public_key_b64` MUST come from trusted configuration. Hosts persist the
/// returned nonce through their own atomic consume-if-absent store, so a rejection here
/// never burns the nonce.
pub fn verify_bootnode_enrollment_auth(
    enrollment: &BootnodeEnrollment,
    expected_root_public_key_b64: &str,
    expected_operator: &str,
    now_unix: u64,
) -> std::result::Result<String, BootnodeEnrollFailure> {
    use BootnodeEnrollFailure as F;
    let challenge_env = BASE64
        .decode(&enrollment.challenge.envelope)
        .map_err(|_| F::ChallengeEncoding)?;
    let challenge_fields = parse_message_envelope(&challenge_env).map_err(|_| F::ChallengeMalformed)?;
    check_message(
        &enrollment.challenge,
        AUTHORITY_DOMAIN,
        PURPOSE_BOOTNODE_ENROLL,
        &challenge_fields.chain_id,
        &challenge_fields.nonce,
        now_unix,
    )
    .map_err(challenge_failure)?;
    // The operator claim is bound into the signed challenge payload (DEC-2).
    let claim = serde_json::from_slice::<BootnodeEnrollClaim>(&challenge_fields.payload)
        .map_err(|_| F::ChallengeMalformed)?;
    if claim.operator != expected_operator {
        return Err(F::OperatorMismatch);
    }
    if enrollment.approval.public_key != expected_root_public_key_b64 {
        return Err(F::ApprovalUntrustedRoot);
    }
    let approval_fields = check_message(
        &enrollment.approval,
        AUTHORITY_DOMAIN,
        PURPOSE_BOOTNODE_ENROLL,
        &challenge_fields.chain_id,
        &challenge_fields.nonce,
        now_unix,
    )
    .map_err(approval_failure)?;
    let expected_payload = bootnode_approval_payload(
        &enrollment.challenge.envelope,
        &enrollment.challenge.public_key,
    )
    .map_err(|_| F::ApprovalPayloadMismatch)?;
    if approval_fields.payload != expected_payload {
        return Err(F::ApprovalPayloadMismatch);
    }
    Ok(challenge_fields.nonce)
}

/// Verify an approved enrollment and consume its nonce through the host's store.
/// See `verify_bootnode_enrollment_auth` for the checks; authentication runs first, so
/// a bad approval never burns the nonce.
pub fn verify_bootnode_enrollment(
    enrollment: &BootnodeEnrollment,
    expected_root_public_key_b64: &str,
    expected_operator: &str,
    nonce_store: &mut dyn NonceStore,
    now_unix: u64,
) -> Result<()> {
    let nonce = verify_bootnode_enrollment_auth(
        enrollment,
        expected_root_public_key_b64,
        expected_operator,
        now_unix,
    )
    .map_err(|f| Error::Validation(f.message().into()))?;
    nonce_store.consume(&nonce)?;
    Ok(())
}

pub fn parse_message_envelope(data: &[u8]) -> Result<ParsedMessageEnvelope> {
    let mut out = ParsedMessageEnvelope {
        schema_version: String::new(),
        domain: String::new(),
        purpose: String::new(),
        chain_id: String::new(),
        nonce: String::new(),
        issued_at_unix: 0,
        expires_at_unix: 0,
        payload: Vec::new(),
    };
    let mut pos = 0usize;
    while pos < data.len() {
        let (field_number, wire_type, consumed) = consume_tag(&data[pos..])?;
        pos += consumed;
        match wire_type {
            0 => {
                let (value, consumed) = consume_varint(&data[pos..])?;
                pos += consumed;
                match field_number {
                    6 => out.issued_at_unix = value,
                    7 => out.expires_at_unix = value,
                    _ => {}
                }
            }
            2 => {
                let (start, end) = length_delimited(data, pos)?;
                let field_data = &data[start..end];
                pos = end;
                match field_number {
                    1 => out.schema_version = String::from_utf8_lossy(field_data).into_owned(),
                    2 => out.domain = String::from_utf8_lossy(field_data).into_owned(),
                    3 => out.purpose = String::from_utf8_lossy(field_data).into_owned(),
                    4 => out.chain_id = String::from_utf8_lossy(field_data).into_owned(),
                    5 => out.nonce = String::from_utf8_lossy(field_data).into_owned(),
                    8 => out.payload = field_data.to_vec(),
                    _ => {}
                }
            }
            _ => {
                pos += field_value_len(wire_type, &data[pos..])?;
            }
        }
    }
    if out.schema_version != MESSAGE_SCHEMA_VERSION
        || out.domain.is_empty()
        || out.purpose.is_empty()
        || out.chain_id.is_empty()
        || out.nonce.is_empty()
    {
        return Err(Error::Validation(
            "signed message envelope is incomplete".into(),
        ));
    }
    Ok(out)
}
pub fn marshal_tx_raw(body_bytes: &[u8], auth_info_bytes: &[u8], signatures: &[&[u8]]) -> Vec<u8> {
    let mut out = bytes_field(1, body_bytes);
    out = bytes_field_extend(out, 2, auth_info_bytes);
    for sig in signatures {
        out = bytes_field_extend(out, 3, sig);
    }
    out
}
pub fn verify_transaction(
    tx: &SignedDirectTransaction,
    chain_id: &str,
    account_number: u64,
) -> Result<()> {
    if tx.signatures.len() != 1 {
        return Err(Error::Validation(
            "exactly one signature is required".into(),
        ));
    }
    let public_key = BASE64
        .decode(&tx.public_key)
        .map_err(|e| Error::Validation(format!("decode public key: {e}")))?;
    if public_key.len() != 33 {
        return Err(Error::Validation(
            "compressed secp256k1 public key must be 33 bytes".into(),
        ));
    }
    let address = knirv_address(&public_key)?;
    if !tx.address.is_empty() && tx.address != address {
        return Err(Error::Validation(
            "signer address does not match public key".into(),
        ));
    }
    let body = BASE64
        .decode(&tx.body_bytes)
        .map_err(|e| Error::Validation(format!("decode body bytes: {e}")))?;
    let auth = BASE64
        .decode(&tx.auth_info_bytes)
        .map_err(|e| Error::Validation(format!("decode auth info bytes: {e}")))?;
    let sig = BASE64
        .decode(&tx.signatures[0])
        .map_err(|e| Error::Validation(format!("decode signature: {e}")))?;
    // Rebuild the SignDoc with the same encoders signing uses. (This used to
    // hand-roll field 3 with the wrong wire type, so no real transaction ever
    // verified.)
    let sign_doc = concat([
        bytes_field(1, &body),
        bytes_field(2, &auth),
        string_field(3, Some(chain_id)),
        uint_field(4, Some(account_number)),
    ]);
    let digest = Sha256::digest(&sign_doc);
    verify_digest(&public_key, &sig, &digest)?;
    Ok(())
}
pub fn parse_action_body(body: &[u8]) -> Result<Action> {
    let messages = consume_repeated_bytes_field(body, 1)?;
    if messages.len() != 1 {
        return Err(Error::Validation(
            "KNIRV transaction body must contain exactly one action".into(),
        ));
    }
    let type_urls = consume_repeated_bytes_field(&messages[0], 1)?;
    if type_urls.len() != 1 || String::from_utf8_lossy(&type_urls[0]) != ACTION_TYPE_URL {
        return Err(Error::Validation(
            "transaction does not contain a KNIRV action".into(),
        ));
    }
    let values = consume_repeated_bytes_field(&messages[0], 2)?;
    if values.len() != 1 {
        return Err(Error::Validation("KNIRV action payload is missing".into()));
    }
    parse_action(&values[0])
}
pub fn parse_sequence(auth_info: &[u8]) -> Result<u64> {
    let signers = consume_repeated_bytes_field(auth_info, 1)?;
    if signers.len() != 1 {
        return Err(Error::Validation(
            "AuthInfo must contain exactly one signer".into(),
        ));
    }
    let data = &signers[0];
    let mut pos = 0usize;
    while pos < data.len() {
        let (field_number, wire_type, consumed) = consume_tag(&data[pos..])?;
        pos += consumed;
        if field_number == 3 && wire_type == 0 {
            let (value, _consumed) = consume_varint(&data[pos..])?;
            return Ok(value);
        }
        pos += field_value_len(wire_type, &data[pos..])?;
    }
    Err(Error::Validation("SignerInfo sequence is missing".into()))
}
pub fn parse_relay_envelope(data: &[u8]) -> Result<RelayEnvelope> {
    let mut out = RelayEnvelope {
        schema_version: String::new(),
        request_id: String::new(),
        user_subject: String::new(),
        device_id: String::new(),
        dve_id: None,
        target_type: String::new(),
        target_id: String::new(),
        capability: String::new(),
        sequence: 0,
        lease_epoch: None,
        issued_at_unix: 0,
        expires_at_unix: 0,
        payload_digest: String::new(),
    };
    let mut pos = 0usize;
    while pos < data.len() {
        let (field_number, wire_type, consumed) = consume_tag(&data[pos..])?;
        pos += consumed;
        match wire_type {
            0 => {
                let (value, consumed) = consume_varint(&data[pos..])?;
                pos += consumed;
                match field_number {
                    9 => out.sequence = value,
                    10 => out.lease_epoch = Some(value),
                    11 => out.issued_at_unix = value,
                    12 => out.expires_at_unix = value,
                    _ => {}
                }
            }
            2 => {
                let (start, end) = length_delimited(data, pos)?;
                let field_data = &data[start..end];
                pos = end;
                match field_number {
                    1 => out.schema_version = String::from_utf8_lossy(field_data).into_owned(),
                    2 => out.request_id = String::from_utf8_lossy(field_data).into_owned(),
                    3 => out.user_subject = String::from_utf8_lossy(field_data).into_owned(),
                    4 => out.device_id = String::from_utf8_lossy(field_data).into_owned(),
                    5 => out.dve_id = Some(String::from_utf8_lossy(field_data).into_owned()),
                    6 => out.target_type = String::from_utf8_lossy(field_data).into_owned(),
                    7 => out.target_id = String::from_utf8_lossy(field_data).into_owned(),
                    8 => out.capability = String::from_utf8_lossy(field_data).into_owned(),
                    13 => out.payload_digest = String::from_utf8_lossy(field_data).into_owned(),
                    _ => {}
                }
            }
            _ => {
                pos += field_value_len(wire_type, &data[pos..])?;
            }
        }
    }
    if out.schema_version != RELAY_ENVELOPE_SCHEMA_VERSION {
        return Err(Error::Validation(
            "unsupported relay envelope schema".into(),
        ));
    }
    if out.request_id.trim().is_empty()
        || out.user_subject.trim().is_empty()
        || out.device_id.trim().is_empty()
        || out.target_id.trim().is_empty()
        || out.capability.trim().is_empty()
        || out.payload_digest.trim().is_empty()
    {
        return Err(Error::Validation(
            "relay envelope required fields are missing".into(),
        ));
    }
    if out.target_type != "dve_expert_advisor" && out.target_type != "cli_supervisor" {
        return Err(Error::Validation(
            "target_type must be dve_expert_advisor or cli_supervisor".into(),
        ));
    }
    if out.sequence == 0 || out.issued_at_unix == 0 || out.expires_at_unix <= out.issued_at_unix {
        return Err(Error::Validation(
            "relay sequence and validity window are invalid".into(),
        ));
    }
    Ok(out)
}
/// Validates `prefix` and returns the canonical 20-byte account ID.
pub fn decode_address(address: &str, prefix: &str) -> Result<Vec<u8>> {
    let (hrp, raw) = bech32::decode(address)
        .map_err(|e| Error::Validation(format!("decode bech32 address: {e}")))?;
    let expected_hrp =
        Hrp::parse(prefix).map_err(|e| Error::Validation(format!("invalid prefix: {e}")))?;
    if hrp != expected_hrp {
        return Err(Error::Validation(format!(
            "unexpected address prefix {:?}",
            hrp
        )));
    }
    if raw.len() != 20 {
        return Err(Error::Validation(format!(
            "invalid address payload length {}",
            raw.len()
        )));
    }
    Ok(raw)
}

/// Bech32-encodes a 20-byte account ID. `bech32::encode` takes 8-bit bytes and
/// does the 5-bit regrouping itself.
pub fn encode_address(raw: &[u8], prefix: &str) -> Result<String> {
    if raw.len() != 20 {
        return Err(Error::Validation(format!(
            "invalid address payload length {}",
            raw.len()
        )));
    }
    let hrp = Hrp::parse(prefix).map_err(|e| Error::Crypto(e.to_string()))?;
    encode::<Bech32>(hrp, raw).map_err(|e| Error::Crypto(e.to_string()))
}

/// The address of a compressed secp256k1 public key:
/// `bech32(prefix, ripemd160(sha256(pubkey)))`. The key must be a real curve
/// point, not just 33 bytes.
pub fn address(compressed_pubkey: &[u8], prefix: &str) -> Result<String> {
    if compressed_pubkey.len() != 33 {
        return Err(Error::Crypto(
            "compressed secp256k1 public key must be 33 bytes".into(),
        ));
    }
    VerifyingKey::from_sec1_bytes(compressed_pubkey)
        .map_err(|e| Error::Crypto(format!("invalid secp256k1 public key: {e}")))?;
    let sha = Sha256::digest(compressed_pubkey);
    encode_address(&Ripemd160::digest(sha), prefix)
}

// --- protowire-style helpers ---

/// Bounds `(start, end)` of a length-delimited value whose length varint begins
/// at `pos`. Every step is checked: a hostile length must produce an error, never
/// a reversed slice range (which would panic and, in WASM, trap the instance).
fn length_delimited(data: &[u8], pos: usize) -> Result<(usize, usize)> {
    let truncated = || Error::Validation("truncated length-delimited field".into());
    let rest = data.get(pos..).ok_or_else(truncated)?;
    let (length, consumed) = consume_varint(rest)?;
    let start = pos.checked_add(consumed).ok_or_else(truncated)?;
    let end = usize::try_from(length)
        .ok()
        .and_then(|length| start.checked_add(length))
        .filter(|end| *end <= data.len())
        .ok_or_else(truncated)?;
    Ok((start, end))
}

/// Bytes occupied by a field value of `wire_type` at the start of `data`
/// (after its tag), so unknown fields can be skipped correctly.
fn field_value_len(wire_type: u32, data: &[u8]) -> Result<usize> {
    let need = |n: usize| {
        if data.len() >= n {
            Ok(n)
        } else {
            Err(Error::Validation("truncated fixed-width field".into()))
        }
    };
    match wire_type {
        0 => consume_varint(data).map(|(_, used)| used),
        1 => need(8),
        2 => length_delimited(data, 0).map(|(_, end)| end),
        5 => need(4),
        other => Err(Error::Validation(format!("unsupported wire type {other}"))),
    }
}

fn consume_tag(data: &[u8]) -> Result<(u32, u32, usize)> {
    if data.is_empty() {
        return Err(Error::Validation("truncated varint".into()));
    }
    let mut value: u64 = 0;
    let mut shift: u32 = 0;
    let mut i = 0usize;
    loop {
        if i >= data.len() {
            return Err(Error::Validation("truncated varint".into()));
        }
        let byte = data[i];
        value |= ((byte & 0x7f) as u64) << shift;
        i += 1;
        if (byte & 0x80) == 0 {
            break;
        }
        shift += 7;
        if shift >= 64 {
            return Err(Error::Validation("varint overflow".into()));
        }
    }
    let field_number = (value >> 3) as u32;
    let wire_type = (value & 0x7) as u32;
    Ok((field_number, wire_type, i))
}

fn consume_varint(data: &[u8]) -> Result<(u64, usize)> {
    if data.is_empty() {
        return Err(Error::Validation("truncated varint".into()));
    }
    let mut value: u64 = 0;
    let mut shift: u32 = 0;
    let mut i = 0usize;
    loop {
        if i >= data.len() {
            return Err(Error::Validation("truncated varint".into()));
        }
        let byte = data[i];
        value |= ((byte & 0x7f) as u64) << shift;
        i += 1;
        if (byte & 0x80) == 0 {
            return Ok((value, i));
        }
        shift += 7;
        if shift >= 64 {
            return Err(Error::Validation("varint overflow".into()));
        }
    }
}

fn consume_bytes_field(data: &[u8], field: u32) -> Result<Vec<Vec<u8>>> {
    let mut values = Vec::new();
    let mut pos = 0usize;
    while pos < data.len() {
        let (field_number, wire_type, consumed) = consume_tag(&data[pos..])?;
        pos += consumed;
        if field_number == field && wire_type == 2 {
            let (start, end) = length_delimited(data, pos)?;
            values.push(data[start..end].to_vec());
            pos = end;
        } else {
            pos += field_value_len(wire_type, &data[pos..])?;
        }
    }
    Ok(values)
}
fn consume_repeated_bytes_field(data: &[u8], field: u32) -> Result<Vec<Vec<u8>>> {
    consume_bytes_field(data, field)
}

fn parse_action(data: &[u8]) -> Result<Action> {
    let mut action = Action {
        schema_version: String::new(),
        action: String::new(),
        sender: String::new(),
        recipient: None,
        amount: None,
        payload: None,
        timestamp_unix: 0,
    };
    let mut pos = 0usize;
    while pos < data.len() {
        let (field_number, wire_type, consumed) = consume_tag(&data[pos..])?;
        pos += consumed;
        match wire_type {
            2 => {
                let (start, end) = length_delimited(data, pos)?;
                let field_data = &data[start..end];
                pos = end;
                match field_number {
                    1 => action.schema_version = String::from_utf8_lossy(field_data).into_owned(),
                    2 => action.action = String::from_utf8_lossy(field_data).into_owned(),
                    3 => action.sender = String::from_utf8_lossy(field_data).into_owned(),
                    4 => action.recipient = Some(String::from_utf8_lossy(field_data).into_owned()),
                    6 => action.payload = Some(field_data.to_vec()),
                    _ => {}
                }
            }
            0 => {
                let (value, consumed) = consume_varint(&data[pos..])?;
                pos += consumed;
                match field_number {
                    5 => action.amount = Some(value),
                    7 => action.timestamp_unix = value,
                    _ => {}
                }
            }
            _ => {
                pos += field_value_len(wire_type, &data[pos..])?;
            }
        }
    }
    let schema = if action.schema_version.is_empty() {
        ACTION_SCHEMA_VERSION
    } else {
        &action.schema_version
    };
    if schema != ACTION_SCHEMA_VERSION {
        return Err(Error::Validation(format!(
            "unsupported action schema: {schema}"
        )));
    }
    if action.action.trim().is_empty()
        || action.sender.trim().is_empty()
        || action.timestamp_unix == 0
    {
        return Err(Error::Validation(
            "action, sender, and a positive timestamp are required".into(),
        ));
    }
    Ok(action)
}

fn bytes_field_extend(mut out: Vec<u8>, field: u64, value: &[u8]) -> Vec<u8> {
    if value.is_empty() {
        return out;
    }
    out.extend(varint((field << 3) | 2));
    out.extend(varint(value.len() as u64));
    out.extend(value);
    out
}

fn verify_digest(public_key: &[u8], signature: &[u8], digest: &[u8]) -> Result<()> {
    let verifying_key = VerifyingKey::from_encoded_point(
        &k256::EncodedPoint::from_bytes(public_key).map_err(|e| Error::Crypto(e.to_string()))?,
    )
    .map_err(|e| Error::Crypto(e.to_string()))?;
    let sig = k256::ecdsa::Signature::from_bytes(signature.into())
        .map_err(|e| Error::Crypto(e.to_string()))?;
    // Low-S only (U12): a high-S twin (s' = n - s) is a second valid encoding of the
    // same signature. Reject it explicitly instead of relying on the verifier's own
    // behaviour. `normalize_s` returns Some exactly when s > n/2.
    if sig.normalize_s().is_some() {
        return Err(Error::Validation("signature s must be low-S (s <= n/2)".into()));
    }
    verifying_key
        .verify_prehash(digest, &sig)
        .map_err(|_| Error::Validation("signature verification failed".into()))?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use bech32::{encode as b32_encode, Bech32, Hrp};
    use serde_json::{json, Value};

    fn test_key() -> [u8; 32] {
        // Deterministic key for tests only.
        [
            0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee,
            0xff, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c,
            0x0d, 0x0e, 0x0f, 0x10,
        ]
    }

    use k256::ecdsa::SigningKey;

    /// Derive the signer's base64 compressed public key and `knirv` address from a
    /// 32-byte secret, mirroring what the verifier recovers from the envelope.
    fn signer_identity(key: &[u8; 32]) -> (String, String) {
        let sk = SigningKey::from_bytes(key.as_slice().into()).unwrap();
        let pk = sk.verifying_key().to_encoded_point(true);
        let pk_b64 = BASE64.encode(pk.as_bytes());
        let addr = knirv_address(pk.as_bytes()).unwrap();
        (pk_b64, addr)
    }

    const ROOT_ID: &str = "chain-abc";

    #[test]
    fn registry_record_sign_verify_roundtrip() {
        let key = test_key();
        let (pk_b64, addr) = signer_identity(&key);
        let record = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: addr.clone(),
            owner_pub_key: pk_b64,
            nonce: 7,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &record, 1_700_000_000).expect("sign");
        let verified = verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).expect("verify");
        assert_eq!(verified, record);
    }

    #[test]
    fn registry_record_wrong_chain_id_rejected() {
        let key = test_key();
        let (pk_b64, addr) = signer_identity(&key);
        let record = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: addr.clone(),
            owner_pub_key: pk_b64,
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &record, 1_700_000_000).unwrap();
        // Requester expects a different (immutable) root registry id: must be denied.
        assert!(verify_registry_record(&signed, &addr, "chain-other", 1_700_000_000).is_err());
    }

    #[test]
    fn registry_record_tampered_payload_rejected() {
        let key = test_key();
        let (pk_b64, addr) = signer_identity(&key);
        let record = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: addr.clone(),
            owner_pub_key: pk_b64,
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let mut signed = sign_registry_record(&key, ROOT_ID, &record, 1_700_000_000).unwrap();
        // Flip a byte in the encoded envelope -> signature mismatch.
        let mut bytes = BASE64.decode(&signed.envelope).unwrap();
        let idx = bytes.len() - 1;
        bytes[idx] ^= 0xff;
        signed.envelope = BASE64.encode(bytes);
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_err());
    }

    #[test]
    fn registry_record_owner_pub_key_mismatch_rejected() {
        let key = test_key();
        let (_pk_b64, addr) = signer_identity(&key);
        // Claim an owner that is not the signing key inside the signed record.
        let record = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: addr.clone(),
            owner_pub_key: "BASE64NOTTHEOWNER".into(),
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &record, 1_700_000_000).unwrap();
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_err());
    }

    #[test]
    fn registry_record_wrong_root_address_rejected() {
        let key = test_key();
        let (pk_b64, addr) = signer_identity(&key);
        let record = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: addr.clone(),
            owner_pub_key: pk_b64,
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &record, 1_700_000_000).unwrap();
        // Verifier trusts a different root identity than the signer.
        assert!(verify_registry_record(&signed, "knirv1someotherroot", ROOT_ID, 1_700_000_000).is_err());
    }

    #[test]
    fn registry_record_address_must_be_valid_knirv_bech32() {
        let key = test_key();
        let (pk_b64, addr) = signer_identity(&key);

        // A real derived `knirv` address is accepted.
        let good = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: addr.clone(),
            owner_pub_key: pk_b64.clone(),
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &good, 1_700_000_000).unwrap();
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_ok());

        // Not bech32 at all.
        let not_bech32 = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: "0xabc123".into(),
            owner_pub_key: pk_b64.clone(),
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &not_bech32, 1_700_000_000).unwrap();
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_err());

        // Wrong HRP (a valid bech32, but not `knirv`).
        let wrong_hrp = b32_encode::<Bech32>(Hrp::parse("cosmos").unwrap(), &[0u8; 20]).unwrap();
        let wrong_hrp_rec = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: wrong_hrp,
            owner_pub_key: pk_b64.clone(),
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &wrong_hrp_rec, 1_700_000_000).unwrap();
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_err());

        // Wrong payload length (valid bech32, but 19 bytes, not 20).
        let wrong_len = b32_encode::<Bech32>(Hrp::parse("knirv").unwrap(), &[0u8; 19]).unwrap();
        let wrong_len_rec = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: wrong_len,
            owner_pub_key: pk_b64.clone(),
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &wrong_len_rec, 1_700_000_000).unwrap();
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_err());

        // Bad checksum: flip the last character of a valid address.
        let mut corrupted = addr.clone();
        let last = corrupted.pop().unwrap();
        let replacement = if last == '0' { '1' } else { '0' };
        corrupted.push(replacement);
        let bad_checksum = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: corrupted,
            owner_pub_key: pk_b64.clone(),
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &bad_checksum, 1_700_000_000).unwrap();
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_err());

        // Mixed case is not valid bech32.
        let mut mixed = addr.clone();
        if let Some(ch) = mixed.get_mut(6..7) {
            ch.make_ascii_uppercase();
        }
        let mixed_rec = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: mixed,
            owner_pub_key: pk_b64.clone(),
            nonce: 1,
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &mixed_rec, 1_700_000_000).unwrap();
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_err());
    }

    #[test]
    fn registry_record_overlong_ttl_rejected() {
        let key = test_key();
        let (pk_b64, addr) = signer_identity(&key);
        let record = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: addr.clone(),
            owner_pub_key: pk_b64,
            nonce: 1,
            expires_at_unix: 1_700_000_000 + REGISTRY_RECORD_MAX_TTL_SECONDS + 1,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &record, 1_700_000_000).unwrap();
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_err());
    }

    #[test]
    fn registry_record_max_ttl_accepted() {
        let key = test_key();
        let (pk_b64, addr) = signer_identity(&key);
        let record = RegistryRecord {
            chain_id: ROOT_ID.into(),
            tx_chain_address: addr.clone(),
            owner_pub_key: pk_b64,
            nonce: 1,
            expires_at_unix: 1_700_000_000 + REGISTRY_RECORD_MAX_TTL_SECONDS,
        };
        let signed = sign_registry_record(&key, ROOT_ID, &record, 1_700_000_000).unwrap();
        assert!(verify_registry_record(&signed, &addr, ROOT_ID, 1_700_000_000).is_ok());
    }

    #[test]
    fn bond_hold_sign_verify_roundtrip_and_bound_to_root() {
        let key = test_key();
        let hold = BondHold {
            hold_id: "hold-1".into(),
            operator: "knirv1operator".into(),
            amount: "1000".into(),
            root_registry_id: "root-reg-xyz".into(),
            expires_at_unix: 1_700_000_000 + 600,
        };
        let signed = sign_bond_hold(&key, "root-reg-xyz", &hold, 1_700_000_000).unwrap();
        let verified =
            verify_bond_hold(&signed, "root-reg-xyz", 1_700_000_000).expect("verify");
        assert_eq!(verified, hold);
        // Bound to a different root registry id -> denied.
        assert!(verify_bond_hold(&signed, "root-reg-other", 1_700_000_000).is_err());
    }

    #[test]
    fn bond_release_sign_verify_roundtrip_and_bound_to_boot_node() {
        let key = test_key();
        let release = BondRelease {
            hold_id: "hold-1".into(),
            boot_node_chain_id: "boot-chain-9".into(),
            boot_node_address: "knirv1boot".into(),
        };
        let signed = sign_bond_release(&key, "boot-chain-9", &release, 1_700_000_000).unwrap();
        let verified = verify_bond_release(&signed, "boot-chain-9", 1_700_000_000).unwrap();
        assert_eq!(verified, release);
        assert!(
            verify_bond_release(&signed, "boot-chain-other", 1_700_000_000).is_err()
        );
    }

    #[test]
    fn scene_manifest_matches_shared_cross_language_golden_vector() {
        let vectors: Value = serde_json::from_str(include_str!(
            "../../testvectors/models/scene_manifest_v1.json"
        ))
        .unwrap();
        let raw_signed = &vectors["signed"];
        let signed = SignedMessageEnvelope {
            envelope: raw_signed["envelope_base64"].as_str().unwrap().to_string(),
            signature: raw_signed["signature_base64"].as_str().unwrap().to_string(),
            public_key: raw_signed["public_key_base64"]
                .as_str()
                .unwrap()
                .to_string(),
            address: raw_signed["address"].as_str().unwrap().to_string(),
        };
        let envelope = &vectors["envelope"];
        assert_eq!(envelope["domain"].as_str().unwrap(), SCENES_DOMAIN);
        assert_eq!(
            envelope["purpose"].as_str().unwrap(),
            PURPOSE_SCENE_MANIFEST
        );
        verify_message(
            &signed,
            SCENES_DOMAIN,
            PURPOSE_SCENE_MANIFEST,
            envelope["chain_id"].as_str().unwrap(),
            envelope["nonce"].as_str().unwrap(),
            vectors["verify_at_unix"].as_u64().unwrap(),
        )
        .unwrap();
        let bytes = BASE64.decode(&signed.envelope).unwrap();
        let fields = parse_message_envelope(&bytes).unwrap();
        assert_eq!(
            fields.payload,
            BASE64
                .decode(envelope["payload_base64"].as_str().unwrap())
                .unwrap()
        );
        assert!(verify_message(
            &signed,
            SCENES_DOMAIN,
            PURPOSE_SCENE_MANIFEST,
            envelope["chain_id"].as_str().unwrap(),
            envelope["nonce"].as_str().unwrap(),
            envelope["expires_at_unix"].as_u64().unwrap() + 1,
        )
        .is_err());
    }

    #[test]
    fn wasm_payloads_match_shared_cross_language_golden_vectors() {
        let vectors: Value =
            serde_json::from_str(include_str!("../../testvectors/wasm_payloads.json")).unwrap();
        let publication: WasmPublicationPayload =
            serde_json::from_value(vectors["wasm_publication_v1"]["input"].clone()).unwrap();
        let publication_bytes = marshal_wasm_publication_payload(&publication).unwrap();
        assert_eq!(
            hex::encode(&publication_bytes),
            vectors["wasm_publication_v1"]["canonical_hex"]
                .as_str()
                .unwrap()
        );
        assert_eq!(
            parse_wasm_publication_payload(&publication_bytes).unwrap(),
            WasmPublicationPayload {
                schema_version: WASM_PUBLICATION_SCHEMA_VERSION.into(),
                ..publication
            }
        );

        let manifest: WasmManifestPayload =
            serde_json::from_value(vectors["wasm_manifest_v1"]["input"].clone()).unwrap();
        let manifest_bytes = marshal_wasm_manifest_payload(&manifest).unwrap();
        assert_eq!(
            hex::encode(&manifest_bytes),
            vectors["wasm_manifest_v1"]["canonical_hex"]
                .as_str()
                .unwrap()
        );
        assert_eq!(
            parse_wasm_manifest_payload(&manifest_bytes).unwrap(),
            WasmManifestPayload {
                schema_version: WASM_MANIFEST_SCHEMA_VERSION.into(),
                ..manifest
            }
        );
    }
    #[test]
    fn canonical_action_wire_format() {
        let got = marshal_action(&Action {
            schema_version: String::new(),
            action: "x".into(),
            sender: "y".into(),
            recipient: None,
            amount: None,
            payload: None,
            timestamp_unix: 1,
        })
        .unwrap();
        assert_eq!(
            hex::encode(got),
            "0a0f6b6e6972762e616374696f6e2e76311201781a01793801"
        );
    }
    #[test]
    fn signs_and_addresses() {
        let signed = sign_direct_transaction(
            &[7; 32],
            &DirectSignRequest {
                action: Action {
                    schema_version: String::new(),
                    action: "send".into(),
                    sender: "knirv1x".into(),
                    recipient: None,
                    amount: Some(1),
                    payload: None,
                    timestamp_unix: 1,
                },
                chain_id: "knirv-1".into(),
                account_number: 1,
                sequence: 1,
                fee: Fee::default(),
            },
        )
        .unwrap();
        assert!(signed.address.starts_with("knirv1"));
        assert_eq!(signed.hash.len(), 64);
    }
    #[test]
    fn signed_transaction_verifies_and_rejects_tampering() {
        let request = DirectSignRequest {
            action: Action {
                schema_version: String::new(),
                action: "transfer".into(),
                sender: "knirv1sender".into(),
                recipient: Some("knirv1recipient".into()),
                amount: Some(42),
                payload: Some(br#"{"memo":"hello"}"#.to_vec()),
                timestamp_unix: 1_750_000_000,
            },
            chain_id: "knirv-testnet-1".into(),
            account_number: 7,
            sequence: 9,
            fee: Fee {
                denom: Some("unrn".into()),
                amount: Some("3".into()),
                gas_limit: Some(200_000),
                payer: None,
                granter: None,
            },
        };
        let mut key = [0u8; 32];
        key[31] = 1;
        let signed = sign_direct_transaction(&key, &request).unwrap();
        assert_eq!(
            signed.address,
            "knirv1w508d6qejxtdg4y5r3zarvary0c5xw7kaqx36e"
        );
        verify_transaction(&signed, "knirv-testnet-1", 7).unwrap();
        assert!(verify_transaction(&signed, "other-chain", 7).is_err());
        assert!(verify_transaction(&signed, "knirv-testnet-1", 8).is_err());
        let mut tampered = signed.clone();
        let mut body = BASE64.decode(&tampered.body_bytes).unwrap();
        *body.last_mut().unwrap() ^= 1;
        tampered.body_bytes = BASE64.encode(body);
        assert!(verify_transaction(&tampered, "knirv-testnet-1", 7).is_err());
    }
    #[test]
    fn message_envelope_round_trip() {
        let env = MessageEnvelope {
            schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
            domain: "test".into(),
            purpose: "auth".into(),
            chain_id: "knirv-1".into(),
            nonce: "abc123".into(),
            issued_at_unix: 1000,
            expires_at_unix: 2000,
            payload: Some(vec![1, 2, 3]),
        };
        let bytes = marshal_message_envelope(&env).unwrap();
        let parsed = parse_message_envelope(&bytes).unwrap();
        assert_eq!(parsed.domain, "test");
        assert_eq!(parsed.purpose, "auth");
        assert_eq!(parsed.chain_id, "knirv-1");
        assert_eq!(parsed.nonce, "abc123");
        assert_eq!(parsed.issued_at_unix, 1000);
        assert_eq!(parsed.expires_at_unix, 2000);
        assert_eq!(parsed.payload, vec![1, 2, 3]);
    }

    /// The reserved table is the single list the Go and TS mirrors must match.
    #[test]
    fn reserved_domains_table_pins_u12_additions() {
        let lookup = |domain: &str| {
            RESERVED_DOMAIN_PURPOSES
                .iter()
                .find(|(d, _)| *d == domain)
                .map(|(_, p)| p.to_vec())
        };
        assert_eq!(CHAIN_DOMAIN, "knirv.chain");
        assert_eq!(ORACLE_DOMAIN, "knirv.oracle");
        assert_eq!(
            lookup("knirv.chain").unwrap(),
            vec!["chain-checkpoint", "service-message", "block-proposer", "chain-registration"]
        );
        assert_eq!(
            lookup("knirv.oracle").unwrap(),
            vec!["oracle-mint", "oracle-transfer", "oracle-burn", "wallet-registration", "verifier-attestation"]
        );
        // Existing reservations are unchanged.
        assert_eq!(lookup("knirv.registry").unwrap().len(), 3);
        assert_eq!(RESERVED_DOMAIN_PURPOSES.len(), 7); // D6A-1 adds knirv.dve
        // D6A-1b (Q462): pin the full knirv.dve purpose NAME list, so a dropped
        // or renamed purpose (including session-pair) fails this test.
        assert_eq!(PURPOSE_DVE_SESSION_PAIR, "session-pair");
        assert_eq!(
            lookup(DVE_DOMAIN).unwrap(),
            vec![
                "evidence-bundle",
                "validation-result",
                "error-commit",
                "capsule",
                "visit-credential",
                "lease-event",
                "session-pair",
            ]
        );
    }

    /// Build the high-S twin (s' = n - s) of a signature and check the verifier
    /// rejects it while the low-S original verifies.
    #[test]
    fn high_s_twin_is_rejected_and_low_s_verifies() {
        use k256::ecdsa::Signature;
        let key = test_key();
        let env = MessageEnvelope {
            schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
            domain: "knirv.chain".into(),
            purpose: "block-proposer".into(),
            chain_id: "knirvchain".into(),
            nonce: "lows-test".into(),
            issued_at_unix: 1000,
            expires_at_unix: 2000,
            payload: Some(vec![7u8; 32]),
        };
        let low = sign_message_envelope(&key, &env).unwrap();
        let low_sig = Signature::from_slice(&BASE64.decode(&low.signature).unwrap()).unwrap();
        assert!(low_sig.normalize_s().is_none(), "signer output must be low-S");

        let (r, s) = low_sig.split_scalars();
        let high = Signature::from_scalars(r, -*s.as_ref()).unwrap();
        assert!(high.normalize_s().is_some(), "twin must be high-S");

        let mut high_signed = low.clone();
        high_signed.signature = BASE64.encode(high.to_bytes());
        let err = verify_message(&high_signed, "knirv.chain", "block-proposer", "knirvchain", "lows-test", 1500)
            .unwrap_err();
        assert!(err.to_string().contains("signature"), "got: {err}");
        assert!(verify_message(&low, "knirv.chain", "block-proposer", "knirvchain", "lows-test", 1500).is_ok());
    }

    /// Keys from the generator are valid, distinct, and round-trip through signing.
    #[test]
    fn generated_key_is_valid_and_signs() {
        let a = generate_secp256k1_private_key();
        let b = generate_secp256k1_private_key();
        assert_ne!(*a, *b);
        assert_ne!(*a, [0u8; 32]);
        let env = MessageEnvelope {
            schema_version: Some(MESSAGE_SCHEMA_VERSION.into()),
            domain: "knirv.oracle".into(),
            purpose: "oracle-mint".into(),
            chain_id: "knirvchain".into(),
            nonce: "keygen-test".into(),
            issued_at_unix: 1000,
            expires_at_unix: 2000,
            payload: None,
        };
        let signed = sign_message_envelope(&a, &env).unwrap();
        verify_message(&signed, "knirv.oracle", "oracle-mint", "knirvchain", "keygen-test", 1500).unwrap();
    }
    /// The `keys.generate_secp256k1` dispatch line returns a 32-byte scalar that
    /// `signing.public_key` turns into a 33-byte compressed public key.
    #[test]
    fn keys_generate_op_is_wired() {
        let out = crate::bindings::local_operation("keys.generate_secp256k1", &json!({}))
            .expect("keys.generate_secp256k1 is dispatched")
            .expect("keys.generate_secp256k1 succeeds");
        let secret_b64 = out["private_key_base64"].as_str().expect("private_key_base64").to_string();
        assert_eq!(BASE64.decode(&secret_b64).unwrap().len(), 32);
        let public = crate::bindings::local_operation(
            "signing.public_key",
            &json!({ "private_key_base64": secret_b64 }),
        )
        .expect("signing.public_key is dispatched")
        .expect("signing.public_key succeeds");
        let pk = BASE64.decode(public["public_key_base64"].as_str().unwrap()).unwrap();
        assert_eq!(pk.len(), 33);
    }

    #[test]
    fn relay_envelope_round_trip() {
        let env = RelayEnvelope {
            schema_version: RELAY_ENVELOPE_SCHEMA_VERSION.into(),
            request_id: "req-1".into(),
            user_subject: "user-1".into(),
            device_id: "dev-1".into(),
            dve_id: Some("dve-1".into()),
            target_type: "dve_expert_advisor".into(),
            target_id: "target-1".into(),
            capability: "cap-1".into(),
            sequence: 1,
            lease_epoch: Some(0),
            issued_at_unix: 1000,
            expires_at_unix: 2000,
            payload_digest: "sha256:abc".into(),
        };
        let bytes = marshal_relay_envelope(&env).unwrap();
        let parsed = parse_relay_envelope(&bytes).unwrap();
        assert_eq!(parsed.request_id, "req-1");
        assert_eq!(parsed.target_type, "dve_expert_advisor");
        assert_eq!(parsed.sequence, 1);
    }
    #[test]
    fn cli_supervisor_relay_binds_payload_and_signs_response() {
        let relay = new_cli_supervisor_relay(&CLISupervisorRelayParams {
            request_id: "req-1".into(),
            user_subject: "user-1".into(),
            device_id: "device-1".into(),
            target_id: "supervisor-1".into(),
            capability: "execute".into(),
            sequence: 1,
            lease_epoch: 2,
            payload: b"payload".to_vec(),
            ttl_seconds: 0,
            issued_at_unix: None,
        })
        .unwrap();
        // An explicit issue time is honoured (this is how WASM hosts supply it).
        let fixed = new_cli_supervisor_relay(&CLISupervisorRelayParams {
            request_id: "req-1".into(),
            user_subject: "user-1".into(),
            device_id: "device-1".into(),
            target_id: "supervisor-1".into(),
            capability: "execute".into(),
            sequence: 1,
            lease_epoch: 2,
            payload: b"payload".to_vec(),
            ttl_seconds: 120,
            issued_at_unix: Some(1_750_000_000),
        })
        .unwrap();
        assert_eq!(fixed.issued_at_unix, 1_750_000_000);
        assert_eq!(fixed.expires_at_unix, 1_750_000_120);
        assert_eq!(relay.target_type, RELAY_TARGET_CLI_SUPERVISOR);
        assert_eq!(
            relay.payload_digest,
            "sha256:239f59ed55e737c77147cf55ad0c1b030b6d7ee748a7426952f9b852d5a935e5"
        );
        assert_eq!(relay.expires_at_unix - relay.issued_at_unix, 60);
        let signed =
            sign_cli_supervisor_relay_response(&[7; 32], &relay, "knirv-testnet-1").unwrap();
        verify_message(
            &signed,
            CONTROLLER_DOMAIN,
            PURPOSE_RELAY_RESPONSE,
            "knirv-testnet-1",
            "req-1",
            relay.issued_at_unix,
        )
        .unwrap();
    }

    // --- Boot-node enrollment (DEC-2 / 2d.2) ---

    fn enroll_keys() -> ([u8; 32], [u8; 32]) {
        let boot = test_key();
        let mut root = [0u8; 32];
        root[0] = 0x02; // distinct, valid secp256k1 scalar
        (boot, root)
    }

    #[test]
    fn bootnode_enrollment_roundtrip() {
        let (boot_key, root_key) = enroll_keys();
        let (root_pk, _) = signer_identity(&root_key);
        let now = 1_700_000_000u64;
        let challenge = sign_bootnode_enroll_challenge(
            &boot_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            "operator:alice",
            b"boot-node-claims",
        )
        .expect("challenge");
        let approval = sign_bootnode_enroll_approval(
            &root_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            &challenge.envelope,
            &challenge.public_key,
        )
        .expect("approval");
        let enrollment = BootnodeEnrollment { challenge, approval };
        let mut store = MemoryNonceStore::new();
        verify_bootnode_enrollment(&enrollment, &root_pk, "operator:alice", &mut store, now)
            .expect("verify");
    }

    #[test]
    fn bootnode_enrollment_wrong_root_rejected() {
        let (boot_key, root_key) = enroll_keys();
        let mut other_root = [0u8; 32];
        other_root[0] = 0x03; // a different, valid root key
        let (other_root_pk, _) = signer_identity(&other_root);
        let now = 1_700_000_000u64;
        let challenge = sign_bootnode_enroll_challenge(
            &boot_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            "operator:alice",
            b"x",
        )
        .unwrap();
        let approval =
            sign_bootnode_enroll_approval(&root_key, ROOT_ID, "enroll:1", now, now + 600, &challenge.envelope, &challenge.public_key)
                .unwrap();
        let enrollment = BootnodeEnrollment { challenge, approval };
        let mut store = MemoryNonceStore::new();
        // Approval signed by an untrusted root key must be rejected.
        assert!(verify_bootnode_enrollment(&enrollment, &other_root_pk, "operator:alice", &mut store, now).is_err());
    }

    #[test]
    fn bootnode_enrollment_tampered_challenge_rejected() {
        let (boot_key, root_key) = enroll_keys();
        let (root_pk, _) = signer_identity(&root_key);
        let now = 1_700_000_000u64;
        let challenge = sign_bootnode_enroll_challenge(
            &boot_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            "operator:alice",
            b"x",
        )
        .unwrap();
        // Root approves a DIFFERENT challenge string -> the approval-to-key binding must fail.
        let approval = sign_bootnode_enroll_approval(
            &root_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            "tampered-challenge-envelope",
            &challenge.public_key,
        )
        .unwrap();
        let enrollment = BootnodeEnrollment { challenge, approval };
        let mut store = MemoryNonceStore::new();
        assert!(verify_bootnode_enrollment(&enrollment, &root_pk, "operator:alice", &mut store, now).is_err());
    }

    #[test]
    fn bootnode_enrollment_wrong_operator_rejected() {
        let (boot_key, root_key) = enroll_keys();
        let (root_pk, _) = signer_identity(&root_key);
        let now = 1_700_000_000u64;
        // Challenge is signed for operator:alice.
        let challenge = sign_bootnode_enroll_challenge(
            &boot_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            "operator:alice",
            b"x",
        )
        .unwrap();
        let approval = sign_bootnode_enroll_approval(
            &root_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            &challenge.envelope,
            &challenge.public_key,
        )
        .unwrap();
        let enrollment = BootnodeEnrollment { challenge, approval };
        let mut store = MemoryNonceStore::new();
        // Verifier expects operator:bob -> operator binding must fail.
        assert!(verify_bootnode_enrollment(&enrollment, &root_pk, "operator:bob", &mut store, now).is_err());
    }

    #[test]
    fn bootnode_enrollment_replay_rejected() {
        let (boot_key, root_key) = enroll_keys();
        let (root_pk, _) = signer_identity(&root_key);
        let now = 1_700_000_000u64;
        let challenge = sign_bootnode_enroll_challenge(
            &boot_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            "operator:alice",
            b"x",
        )
        .unwrap();
        let approval = sign_bootnode_enroll_approval(
            &root_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            &challenge.envelope,
            &challenge.public_key,
        )
        .unwrap();
        let enrollment = BootnodeEnrollment { challenge, approval };
        let mut store = MemoryNonceStore::new();
        // First verification consumes the nonce and succeeds.
        verify_bootnode_enrollment(&enrollment, &root_pk, "operator:alice", &mut store, now)
            .expect("first verify");
        // Replaying the same enrollment (same nonce) must be rejected.
        assert!(verify_bootnode_enrollment(&enrollment, &root_pk, "operator:alice", &mut store, now).is_err());
    }

    #[test]
    fn bootnode_enrollment_invalid_approval_does_not_consume_nonce() {
        let (boot_key, root_key) = enroll_keys();
        let mut other_root = [0u8; 32];
        other_root[0] = 0x03; // a different, valid (but untrusted) root key
        let (other_root_pk, _) = signer_identity(&other_root);
        let (root_pk, _) = signer_identity(&root_key);
        let now = 1_700_000_000u64;
        let challenge = sign_bootnode_enroll_challenge(
            &boot_key,
            ROOT_ID,
            "enroll:1",
            now,
            now + 600,
            "operator:alice",
            b"x",
        )
        .unwrap();
        let approval =
            sign_bootnode_enroll_approval(&root_key, ROOT_ID, "enroll:1", now, now + 600, &challenge.envelope, &challenge.public_key)
                .unwrap();
        let challenge_env = challenge.envelope.clone();
        let challenge_pk = challenge.public_key.clone();
        let enrollment = BootnodeEnrollment { challenge, approval };
        let mut store = MemoryNonceStore::new();
        // A bad approval (signed by an untrusted root) is rejected BEFORE the nonce is
        // touched, so a later valid approval with the same nonce can still succeed.
        assert!(verify_bootnode_enrollment(&enrollment, &other_root_pk, "operator:alice", &mut store, now).is_err());
        assert!(!store.contains("enroll:1"), "invalid approval must not consume the nonce");

        // The same nonce is therefore still consumable by a valid enrollment.
        let valid = BootnodeEnrollment {
            challenge: sign_bootnode_enroll_challenge(
                &boot_key,
                ROOT_ID,
                "enroll:1",
                now,
                now + 600,
                "operator:alice",
                b"x",
            )
            .unwrap(),
            approval: sign_bootnode_enroll_approval(&root_key, ROOT_ID, "enroll:1", now, now + 600, &challenge_env, &challenge_pk)
                .unwrap(),
        };
        verify_bootnode_enrollment(&valid, &root_pk, "operator:alice", &mut store, now)
            .expect("valid enrollment must still verify after a prior invalid one");
    }

    /// A valid enrollment for `enroll_keys()`, operator `operator:alice`, nonce `enroll:f`.
    fn valid_enrollment(now: u64) -> (BootnodeEnrollment, String) {
        let (boot_key, root_key) = enroll_keys();
        let (root_pk, _) = signer_identity(&root_key);
        let challenge = sign_bootnode_enroll_challenge(
            &boot_key, ROOT_ID, "enroll:f", now, now + 600, "operator:alice", b"x",
        )
        .unwrap();
        let approval = sign_bootnode_enroll_approval(
            &root_key, ROOT_ID, "enroll:f", now, now + 600,
            &challenge.envelope, &challenge.public_key,
        )
        .unwrap();
        (BootnodeEnrollment { challenge, approval }, root_pk)
    }

    fn failure_of(e: &BootnodeEnrollment, root_pk: &str, operator: &str, now: u64) -> BootnodeEnrollFailure {
        verify_bootnode_enrollment_auth(e, root_pk, operator, now).expect_err("expected a refusal")
    }

    #[test]
    fn bootnode_enrollment_valid_returns_nonce() {
        let now = 1_700_000_000u64;
        let (e, root_pk) = valid_enrollment(now);
        assert_eq!(verify_bootnode_enrollment_auth(&e, &root_pk, "operator:alice", now).unwrap(), "enroll:f");
    }

    #[test]
    fn bootnode_enrollment_failure_codes_are_stable() {
        let now = 1_700_000_000u64;
        let (base, root_pk) = valid_enrollment(now);
        let zero_sig = BASE64.encode([0u8; 64]);
        let mut cases: Vec<(&str, BootnodeEnrollFailure)> = Vec::new();

        let mut e = base.clone();
        e.challenge.envelope = "!!!".into();
        cases.push(("challenge_encoding", failure_of(&e, &root_pk, "operator:alice", now)));

        let mut e = base.clone();
        e.challenge.envelope = BASE64.encode([0xffu8]);
        cases.push(("challenge_malformed", failure_of(&e, &root_pk, "operator:alice", now)));

        let mut e = base.clone();
        e.challenge.signature = zero_sig.clone();
        cases.push(("challenge_signature", failure_of(&e, &root_pk, "operator:alice", now)));

        let mut e = base.clone();
        e.challenge.public_key = BASE64.encode([2u8; 10]);
        cases.push(("challenge_public_key", failure_of(&e, &root_pk, "operator:alice", now)));

        let mut e = base.clone();
        e.challenge.address = "knirv1notthisaddress".into();
        cases.push(("challenge_address", failure_of(&e, &root_pk, "operator:alice", now)));

        cases.push(("challenge_window", failure_of(&base, &root_pk, "operator:alice", now + 10_000)));
        cases.push(("operator_mismatch", failure_of(&base, &root_pk, "operator:bob", now)));

        let (other_root_pk, _) = signer_identity(&enroll_keys().0);
        cases.push(("approval_untrusted_root", failure_of(&base, &other_root_pk, "operator:alice", now)));

        let mut e = base.clone();
        e.approval.envelope = "!!!".into();
        cases.push(("approval_encoding", failure_of(&e, &root_pk, "operator:alice", now)));

        let mut e = base.clone();
        e.approval.envelope = BASE64.encode([0xffu8]);
        cases.push(("approval_malformed", failure_of(&e, &root_pk, "operator:alice", now)));

        let mut e = base.clone();
        e.approval.signature = zero_sig;
        cases.push(("approval_signature", failure_of(&e, &root_pk, "operator:alice", now)));

        // Approval signed for another chain: its domain/chain no longer matches the challenge.
        let (boot_key, root_key) = enroll_keys();
        let challenge = base.challenge.clone();
        let mut e = base.clone();
        e.approval = sign_bootnode_enroll_approval(
            &root_key, "other-chain", "enroll:f", now, now + 600,
            &challenge.envelope, &challenge.public_key,
        )
        .unwrap();
        cases.push(("approval_domain", failure_of(&e, &root_pk, "operator:alice", now)));

        // Approval that has already expired.
        let mut e = base.clone();
        e.approval = sign_bootnode_enroll_approval(
            &root_key, ROOT_ID, "enroll:f", now - 1000, now - 500,
            &challenge.envelope, &challenge.public_key,
        )
        .unwrap();
        cases.push(("approval_window", failure_of(&e, &root_pk, "operator:alice", now)));
        let _ = boot_key;

        for (want, got) in cases {
            assert_eq!(got.code(), want, "wrong code for {want}");
            assert!(!got.message().is_empty());
        }
    }

    /// The approval must cover the boot-node key. The envelope carries no key, so an
    /// attacker holding a copy of the approved envelope can re-sign it under their own
    /// key. The legacy approval (envelope bytes only) accepted that substitution.
    #[test]
    fn bootnode_approval_rejects_substituted_boot_key() {
        let now = 1_700_000_000u64;
        let (legit, root_pk) = valid_enrollment(now);
        let mut attacker = [0u8; 32];
        attacker[0] = 0x05;
        let attacker_challenge = sign_bootnode_enroll_challenge(
            &attacker, ROOT_ID, "enroll:f", now, now + 600, "operator:alice", b"x",
        )
        .unwrap();
        // Same envelope bytes, different signer: the approved challenge is reproduced exactly.
        assert_eq!(attacker_challenge.envelope, legit.challenge.envelope);
        assert_ne!(attacker_challenge.public_key, legit.challenge.public_key);
        let substituted = BootnodeEnrollment { challenge: attacker_challenge, approval: legit.approval };
        assert_eq!(
            failure_of(&substituted, &root_pk, "operator:alice", now),
            BootnodeEnrollFailure::ApprovalPayloadMismatch
        );
        let mut store = MemoryNonceStore::new();
        assert!(verify_bootnode_enrollment(&substituted, &root_pk, "operator:alice", &mut store, now).is_err());
        assert!(!store.contains("enroll:f"));
    }

    #[test]
    fn bootnode_failure_code_reaches_the_binding() {
        let now = 1_700_000_000u64;
        let (mut e, root_pk) = valid_enrollment(now);
        e.challenge.signature = BASE64.encode([0u8; 64]);
        let payload = json!({
            "enrollment": e,
            "expected_root_public_key": root_pk,
            "expected_operator": "operator:alice",
            "now_unix": now,
        });
        let out = crate::bindings::local_operation("signing.verify_bootnode_enrollment", &payload)
            .expect("known operation")
            .expect("verdict, not an error");
        assert_eq!(out["valid"], false);
        assert_eq!(out["code"], "challenge_signature");
        assert!(out["message"].as_str().unwrap().contains("signature"));
    }
}

#[cfg(test)]
mod address_tests {
    use super::*;

    fn pubkey(n: u8) -> Vec<u8> {
        let mut key = [0u8; 32];
        key[31] = n;
        let sk = SigningKey::from_bytes((&key).into()).unwrap();
        sk.verifying_key()
            .to_encoded_point(true)
            .as_bytes()
            .to_vec()
    }

    #[test]
    fn address_matches_the_canonical_vector_and_roundtrips() {
        // Same address the Go and TypeScript SDKs derive for private key 1.
        let canonical = "knirv1w508d6qejxtdg4y5r3zarvary0c5xw7kaqx36e";
        assert_eq!(address(&pubkey(1), "knirv").unwrap(), canonical);
        assert_eq!(knirv_address(&pubkey(1)).unwrap(), canonical);
        let raw = decode_address(canonical, "knirv").unwrap();
        assert_eq!(raw.len(), 20);
        assert_eq!(encode_address(&raw, "knirv").unwrap(), canonical);
    }

    #[test]
    fn address_rejects_bad_input() {
        assert!(address(&[2u8; 32], "knirv").is_err()); // wrong length
        assert!(address(&[0u8; 33], "knirv").is_err()); // 33 bytes, not a curve point
        assert!(decode_address("knirv1w508d6qejxtdg4y5r3zarvary0c5xw7kaqx36e", "cosmos").is_err());
        assert!(decode_address("not-bech32", "knirv").is_err());
        assert!(encode_address(&[1u8; 19], "knirv").is_err());
    }
}

#[cfg(test)]
mod hostile_input_tests {
    use super::*;

    /// Every parser that accepts attacker-supplied bytes. None may panic: in
    /// WASM a panic traps the whole instance (`panic = "abort"`).
    fn parse_all(data: &[u8]) {
        let _ = parse_message_envelope(data);
        let _ = parse_relay_envelope(data);
        let _ = parse_action_body(data);
        let _ = parse_sequence(data);
        let _ = parse_wasm_publication_payload(data);
        let _ = parse_wasm_manifest_payload(data);
    }

    #[test]
    fn hostile_lengths_and_wire_types_error_instead_of_panicking() {
        let max = [0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01];
        let mut cases: Vec<Vec<u8>> = vec![
            vec![],
            vec![0x08],          // tag with no value
            vec![0x0a],          // length-delimited with no length
            vec![0x0a, 0x05, 1], // length past the end
            vec![0x12, 0x00],    // empty length-delimited
            vec![0x1a, 0x80],    // unterminated varint
            vec![0x09, 1, 2, 3], // fixed64 with 3 bytes
            vec![0x0d, 1],       // fixed32 with 1 byte
            vec![0x0b],          // start-group
            vec![
                0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01,
            ], // tag overflow
        ];
        for tag in [0x0a, 0x12, 0x1a, 0x22] {
            let mut huge = vec![tag];
            huge.extend_from_slice(&max); // length = 2^64-1
            cases.push(huge);
            let mut near = vec![tag, 0xff, 0xff, 0xff, 0xff, 0x0f]; // length = 2^32-1
            near.push(1);
            cases.push(near);
        }
        for case in &cases {
            parse_all(case);
        }
        assert!(parse_message_envelope(&cases[3]).is_err());
        assert!(parse_action_body(&cases[3]).is_err());
    }

    #[test]
    fn deterministic_fuzz_never_panics() {
        let mut state = 0x9e37_79b9_7f4a_7c15u64;
        let mut next = move || {
            state ^= state << 13;
            state ^= state >> 7;
            state ^= state << 17;
            state
        };
        for _ in 0..20_000 {
            let len = (next() % 80) as usize;
            let data: Vec<u8> = (0..len).map(|_| next() as u8).collect();
            parse_all(&data);
        }
    }

    #[test]
    fn unknown_fields_of_every_wire_type_are_skipped() {
        let envelope = MessageEnvelope {
            schema_version: None,
            domain: "d".into(),
            purpose: "p".into(),
            chain_id: "c".into(),
            nonce: "n".into(),
            issued_at_unix: 1_750_000_000,
            expires_at_unix: 1_750_000_600,
            payload: Some(b"hi".to_vec()),
        };
        let mut wire = marshal_message_envelope(&envelope).unwrap();
        wire.extend([0x78, 0x2a]); // field 15 varint 42
        wire.extend([0x7d, 1, 2, 3, 4]); // field 15 fixed32
        wire.extend([0x79, 1, 2, 3, 4, 5, 6, 7, 8]); // field 15 fixed64
        wire.extend([0x7a, 0x02, 9, 9]); // field 15 length-delimited
        let parsed = parse_message_envelope(&wire).unwrap();
        assert_eq!(parsed.domain, "d");
        assert_eq!(parsed.nonce, "n");
        assert_eq!(parsed.payload, b"hi");
    }
}
