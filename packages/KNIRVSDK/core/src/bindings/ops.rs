//! `authority.*` and `secrets.*` binding operations.
//!
//! Hex is used for hashes and keys, base64 for passwords and opaque bytes.
//! Verification failures are normal results (`{"valid":false,"code":…}`), not
//! binding errors, so callers can map `code` to their own error types.
use super::{bytes, payload_as, private_key, required_string, BindingError};
use crate::authority::{self, AuthorityError, Record, Registry, SessionCert, Tier};
use crate::replication;
#[cfg(feature = "secrets")]
use crate::secrets;
#[cfg(feature = "relay-e2e")]
use crate::relay_e2e;
use crate::signing;
use crate::uri;
use base64::{engine::general_purpose::STANDARD as BASE64, Engine as _};
#[cfg(feature = "secrets")]
use serde::Deserialize;
use serde_json::{json, Value};

type Op = Result<Value, BindingError>;

/// Operations safe on any host: everything except the secrets operations that
/// read the filesystem themselves. The byte-based `secrets.*` operations are
/// included (when the `secrets` feature is on): the host reads the file and the
/// environment, the core does the decrypting and deciding.
pub(super) fn dispatch_portable(operation: &str, payload: &Value) -> Option<Op> {
    dispatch_inner(operation, payload)
        .or_else(|| secrets_portable(operation, payload))
        .or_else(|| relay_e2e_portable(operation, payload))
}

/// Everything, including the `secrets.*` operations that read files directly.
pub(super) fn dispatch(operation: &str, payload: &Value) -> Option<Op> {
    dispatch_portable(operation, payload).or_else(|| secrets_native(operation, payload))
}

#[cfg(feature = "secrets")]
fn secrets_portable(operation: &str, payload: &Value) -> Option<Op> {
    Some(match operation {
        "secrets.search_paths" => search_paths(payload),
        "secrets.kdf_params" => kdf_params(payload),
        "secrets.scrypt_derive" => scrypt_derive(payload),
        "secrets.decrypt_bytes" => decrypt_bytes(payload),
        "secrets.fields_bytes" => fields_bytes(payload),
        "secrets.parse_fields" => parse_fields(payload),
        "secrets.open_bytes" => open_bytes(payload),
        "secrets.bao_seal_key" => bao_seal_key(payload),
        "secrets.signer_role" => signer_role(payload),
        "secrets.bao_signer_name" => bao_signer_name(payload),
        "secrets.raw_sign_validate" => raw_sign_validate(payload),
        _ => return None,
    })
}

#[cfg(not(feature = "secrets"))]
fn secrets_portable(_: &str, _: &Value) -> Option<Op> {
    None
}

#[cfg(all(feature = "secrets", not(target_family = "wasm")))]
fn secrets_native(operation: &str, payload: &Value) -> Option<Op> {
    Some(match operation {
        "secrets.find" => find(payload),
        "secrets.decrypt" => decrypt(payload),
        "secrets.fields" => fields(payload),
        "secrets.open" => open(payload),
        _ => return None,
    })
}

#[cfg(not(all(feature = "secrets", not(target_family = "wasm"))))]
fn secrets_native(_: &str, _: &Value) -> Option<Op> {
    None
}

fn dispatch_inner(operation: &str, payload: &Value) -> Option<Op> {
    Some(match operation {
        "evidence.build_event_log" => evidence_build(payload),
        "evidence.verify_event_log" => evidence_verify(payload),
        "evidence.validate_event_payload" => evidence_validate_event_payload(payload),
        "evidence.merkle_root" => evidence_merkle_root(payload),
        "evidence.verify_artifact_merkle" => evidence_verify_merkle(payload),
        "evidence.sha256" => evidence_sha256(payload),
        "evidence.signing_message" => evidence_signing_message(payload),
        #[cfg(feature = "ed25519")]
        "evidence.ed25519_verify" => evidence_ed25519_verify(payload),
        #[cfg(feature = "ed25519")]
        "evidence.ed25519_public_key" => evidence_ed25519_public_key(payload),
        #[cfg(feature = "ed25519")]
        "evidence.ed25519_public_from_seed" => evidence_ed25519_public_from_seed(payload),
        #[cfg(feature = "ed25519")]
        "evidence.ed25519_sign" => evidence_ed25519_sign(payload),
        #[cfg(feature = "ed25519")]
        "evidence.ed25519_key_id" => evidence_ed25519_key_id(payload),
        #[cfg(feature = "mldsa")]
        "mldsa.ml_dsa65_verify" => mldsa_verify(payload),
        #[cfg(feature = "mldsa")]
        "mldsa.ml_dsa65_public_key" => mldsa_public_key(payload),
        #[cfg(feature = "mldsa")]
        "mldsa.ml_dsa65_sign" => mldsa_sign(payload),
        "authority.tier_target_bits" => tier_target_bits(payload),
        "authority.action_digest" => action_digest(payload),
        "authority.header" => header(payload),
        "authority.meets_target" => meets_target(payload),
        "authority.mine" => mine(payload),
        "authority.mine_header" => mine_header(payload),
        "authority.record_envelope" => record_envelope(payload),
        "authority.cert_envelope" => cert_envelope(payload),
        "authority.verify_cert" => verify_cert(payload),
        "authority.verify_record" => verify_record(payload),
        "signing.parse_action_body" => sign_parse_action_body(payload),
        "signing.parse_sequence" => sign_parse_sequence(payload),
        "signing.build_sign_doc" => sign_build_sign_doc(payload),
        "signing.marshal_tx_raw" => sign_marshal_tx_raw(payload),
        "signing.verify_message_payload" => sign_verify_message_payload(payload),
        "signing.parse_message_envelope" => sign_parse_message_envelope(payload),
        "signing.sign_registry_record" => sign_registry_record(payload),
        "signing.verify_registry_record" => verify_registry_record(payload),
        "signing.sign_bond_hold" => sign_bond_hold(payload),
        "signing.verify_bond_hold" => verify_bond_hold(payload),
        "signing.sign_bond_release" => sign_bond_release(payload),
        "signing.verify_bond_release" => verify_bond_release(payload),
        "signing.sign_bootnode_enroll_challenge" => sign_bootnode_enroll_challenge(payload),
        "signing.sign_bootnode_enroll_approval" => sign_bootnode_enroll_approval(payload),
        "signing.verify_bootnode_enrollment" => verify_bootnode_enrollment(payload),
        "signing.public_key" => sign_public_key(payload),
        "keys.generate_secp256k1" => keys_generate_secp256k1(payload),
        "address.encode_raw" => address_encode_raw(payload),
        "replication.head_payload" => repl_head_payload(payload),
        "replication.head_hash" => repl_head_hash(payload),
        "replication.head_validate" => repl_head_validate(payload),
        "replication.compare" => repl_compare(payload),
        "replication.verify_head" => repl_verify_head(payload),
        "replication.pull_payload" => repl_pull_payload(payload),
        "replication.verify_pull" => repl_verify_pull(payload),
        "uri.parse" => uri_parse(payload),
        "uri.derive_id" => uri_id(payload, uri::derive_id),
        "uri.normalize_id" => uri_id(payload, uri::normalize_id),
        "uri.registry" => Ok(json!({
            "resource_types": uri::RESOURCE_TYPES,
            "query_keys": uri::QUERY_KEYS,
        })),
        _ => return None,
    })
}

fn invalid(message: impl Into<String>) -> BindingError {
    BindingError::invalid(message)
}

fn hex32(payload: &Value, field: &str) -> Result<[u8; 32], BindingError> {
    let bytes = hex::decode(required_string(payload, field)?)
        .map_err(|e| invalid(format!("invalid {field} hex: {e}")))?;
    bytes
        .try_into()
        .map_err(|v: Vec<u8>| invalid(format!("{field} must be 32 bytes, got {}", v.len())))
}

fn tier(payload: &Value) -> Result<Tier, BindingError> {
    let raw = payload
        .get("tier")
        .and_then(Value::as_u64)
        .ok_or_else(|| invalid("tier is required"))?;
    u8::try_from(raw)
        .map_err(|_| invalid("invalid tier"))
        .and_then(|t| Tier::try_from(t).map_err(invalid))
}

fn version(payload: &Value) -> Result<u8, BindingError> {
    match payload.get("version") {
        None | Some(Value::Null) => Ok(authority::HEADER_VERSION),
        Some(v) => v
            .as_u64()
            .and_then(|v| u8::try_from(v).ok())
            .ok_or_else(|| invalid("version must be a u8")),
    }
}

fn u32_field(payload: &Value, field: &str) -> Result<u32, BindingError> {
    payload
        .get(field)
        .and_then(Value::as_u64)
        .and_then(|v| u32::try_from(v).ok())
        .ok_or_else(|| invalid(format!("{field} must be a u32")))
}

fn now_unix(payload: &Value) -> Result<i64, BindingError> {
    payload
        .get("now_unix")
        .and_then(Value::as_i64)
        .ok_or_else(|| invalid("now_unix is required"))
}

fn u64_field(payload: &Value, field: &str) -> Result<u64, BindingError> {
    payload
        .get(field)
        .and_then(Value::as_u64)
        .ok_or_else(|| invalid(format!("{field} is required")))
}

#[cfg(test)]
mod cortex_child_key_core_tests {
    use crate::childkey::{derive_child_key, ChildBinding, CHILD_ALG_SECP256K1};

    fn golden_binding() -> ChildBinding<'static> {
        ChildBinding {
            owner_cortex_id: "cortex-owner-C",
            grant_id: "grant-1",
            record_scope: "error_node",
            cap_nrn: 10,
            expires_at_unix: 1_900_000_000,
        }
    }

    #[test]
    fn core_path_derives_the_golden_child() {
        let master =
            hex::decode("0000000000000000000000000000000000000000000000000000000000000001")
                .unwrap();
        let key = derive_child_key(&master, &golden_binding(), CHILD_ALG_SECP256K1).unwrap();
        assert_eq!(
            hex::encode(key.public_key),
            "030a5492ebc5b034fcffa1e8633bb7429c215a51b2071a28df1319023a5a68b715"
        );
        assert_eq!(key.address, "knirv1cmlrx90v3c6tdazz6jkks8ssucnpascysx75p4");
        assert_eq!(key.child_alg, "secp256k1");
        assert!(derive_child_key(&master, &golden_binding(), "ml-dsa-65").is_err());
    }
}

/// Binding errors carry the failure class as a `[ErrX] ` prefix so callers can
/// rebuild typed errors without a second wire field.
fn coded(e: AuthorityError) -> BindingError {
    invalid(format!("[{}] {}", e.kind.code(), e))
}

/// A failed authority check is data; a malformed request is an error.
fn verdict(result: Result<(), AuthorityError>) -> Op {
    match result {
        Ok(()) => Ok(json!({ "valid": true })),
        Err(e) if e.kind == authority::Failure::Invalid => Err(coded(e)),
        Err(e) => Ok(json!({
            "valid": false,
            "code": e.kind.code(),
            "message": e.to_string(),
        })),
    }
}

fn envelope_json(e: &crate::signing::MessageEnvelope) -> Value {
    json!({
        "domain": e.domain,
        "purpose": e.purpose,
        "chain_id": e.chain_id,
        "nonce": e.nonce,
        "issued_at_unix": e.issued_at_unix,
        "expires_at_unix": e.expires_at_unix,
        "payload_base64": BASE64.encode(e.payload.as_deref().unwrap_or_default()),
    })
}

fn tier_target_bits(payload: &Value) -> Op {
    Ok(json!({ "bits": authority::tier_target_bits(tier(payload)?) }))
}

fn action_digest(payload: &Value) -> Op {
    let digest = authority::action_digest(
        tier(payload)?,
        required_string(payload, "domain")?,
        required_string(payload, "scope")?,
        required_string(payload, "operator")?,
        payload
            .get("epoch")
            .and_then(Value::as_u64)
            .ok_or_else(|| invalid("epoch is required"))?,
        &hex32(payload, "canonical_action_hash")?,
        &hex32(payload, "prev_record_hash")?,
    );
    Ok(json!({ "digest": hex::encode(digest) }))
}

fn meets_target(payload: &Value) -> Op {
    Ok(json!({
        "meets_target": authority::meets_target(&hex32(payload, "witness")?, u32_field(payload, "nbits")?)
    }))
}

fn header(payload: &Value) -> Op {
    let nbits = u32_field(payload, "nbits")?;
    let header = authority::Header::new(
        &hex32(payload, "prev_hash")?,
        &hex32(payload, "merkle")?,
        u32_field(payload, "ntime")?,
        nbits,
        u32_field(payload, "nonce")?,
        version(payload)?,
        tier(payload)?,
    );
    let witness = header.witness();
    Ok(json!({
        "header": hex::encode(header.0),
        "witness": hex::encode(witness),
        "meets_target": authority::meets_target(&witness, nbits),
    }))
}

fn mine_header(payload: &Value) -> Op {
    let nbits = u32_field(payload, "nbits")?;
    let (header, nonce) = authority::mine(
        &hex32(payload, "prev_hash")?,
        &hex32(payload, "merkle")?,
        u32_field(payload, "ntime")?,
        nbits,
        u32_field(payload, "start_nonce")?,
        version(payload)?,
        tier(payload)?,
    )
    .map_err(coded)?;
    Ok(json!({
        "header": hex::encode(header.0),
        "nonce": nonce,
        "witness": hex::encode(header.witness()),
    }))
}

fn record_of(payload: &Value) -> Result<Record, BindingError> {
    payload_as(
        payload
            .get("record")
            .ok_or_else(|| invalid("record is required"))?,
    )
}

fn mine(payload: &Value) -> Op {
    let mut record = record_of(payload)?;
    record.mine(u32_field(payload, "ntime")?).map_err(coded)?;
    serde_json::to_value(&record).map_err(|e| invalid(e.to_string()))
}

fn record_envelope(payload: &Value) -> Op {
    let record = record_of(payload)?;
    Ok(json!({
        "digest": hex::encode(record.digest()),
        "envelope": envelope_json(&record.envelope()),
    }))
}

fn cert_of(payload: &Value) -> Result<SessionCert, BindingError> {
    payload_as(
        payload
            .get("cert")
            .ok_or_else(|| invalid("cert is required"))?,
    )
}

fn cert_envelope(payload: &Value) -> Op {
    let cert = cert_of(payload)?;
    cert.validate().map_err(coded)?;
    Ok(json!({ "envelope": envelope_json(&cert.envelope()) }))
}

fn verify_cert(payload: &Value) -> Op {
    let cert = cert_of(payload)?;
    let long_term = hex::decode(required_string(payload, "long_term_pub")?)
        .map_err(|e| invalid(format!("invalid long_term_pub hex: {e}")))?;
    verdict(cert.verify(&long_term, now_unix(payload)?))
}

fn verify_record(payload: &Value) -> Op {
    let record = record_of(payload)?;
    let registry: Registry = payload_as(
        payload
            .get("registry")
            .ok_or_else(|| invalid("registry is required"))?,
    )?;
    verdict(authority::verify(&record, &registry, now_unix(payload)?))
}

#[cfg(feature = "secrets")]
#[derive(Deserialize)]
struct Kind {
    kind: String,
}

#[cfg(feature = "secrets")]
fn kind_of(payload: &Value) -> Result<String, BindingError> {
    let Kind { kind } = payload_as(payload)?;
    match kind.as_str() {
        "root" | "boot" => Ok(kind),
        other => Err(invalid(format!(
            "unknown key kind {other:?} (want root or boot)"
        ))),
    }
}

/// `secrets.search_paths`. With a `context` (the host's environment and
/// directories) the order is a pure function of it; without one the process's
/// own environment is used, which only makes sense natively.
#[cfg(feature = "secrets")]
fn search_paths(payload: &Value) -> Op {
    let context = match payload.get("context") {
        Some(value) if !value.is_null() => payload_as::<secrets::PathContext>(value)?,
        _ => secrets::PathContext::from_process(),
    };
    let paths = if kind_of(payload)? == "root" {
        secrets::root_search_paths_in(&context)
    } else {
        secrets::boot_search_paths_in(&context)
    };
    Ok(json!({ "paths": paths }))
}

#[cfg(all(feature = "secrets", not(target_family = "wasm")))]
fn find(payload: &Value) -> Op {
    let path = if kind_of(payload)? == "root" {
        secrets::find_root()
    } else {
        secrets::find_boot()
    };
    Ok(json!({ "path": path }))
}

#[cfg(feature = "secrets")]
fn password(payload: &Value) -> Result<Vec<u8>, BindingError> {
    BASE64
        .decode(required_string(payload, "password_base64")?)
        .map_err(|e| invalid(format!("invalid password_base64: {e}")))
}

#[cfg(all(feature = "secrets", not(target_family = "wasm")))]
fn decrypt(payload: &Value) -> Op {
    let plaintext = secrets::decrypt_file(required_string(payload, "path")?, &password(payload)?)
        .map_err(BindingError::from_sdk)?;
    Ok(json!({ "plaintext_base64": BASE64.encode(plaintext) }))
}

#[cfg(feature = "secrets")]
fn parse_fields(payload: &Value) -> Op {
    let data = BASE64
        .decode(required_string(payload, "data_base64")?)
        .map_err(|e| invalid(format!("invalid data_base64: {e}")))?;
    let fields = secrets::parse_fields(&data).map_err(BindingError::from_sdk)?;
    serde_json::to_value(fields).map_err(|e| invalid(e.to_string()))
}

#[cfg(all(feature = "secrets", not(target_family = "wasm")))]
fn fields(payload: &Value) -> Op {
    let fields = secrets::decrypt_fields(required_string(payload, "path")?, &password(payload)?)
        .map_err(BindingError::from_sdk)?;
    serde_json::to_value(fields).map_err(|e| invalid(e.to_string()))
}

#[cfg(all(feature = "secrets", not(target_family = "wasm")))]
fn open(payload: &Value) -> Op {
    let path = required_string(payload, "path")?;
    let password = password(payload)?;
    let value = if kind_of(payload)? == "root" {
        serde_json::to_value(secrets::open_root(path, &password).map_err(BindingError::from_sdk)?)
    } else {
        serde_json::to_value(secrets::open_boot(path, &password).map_err(BindingError::from_sdk)?)
    };
    value.map_err(|e| invalid(e.to_string()))
}

fn uri_id(payload: &Value, f: fn(&str) -> String) -> Op {
    let raw = payload
        .get("raw")
        .and_then(Value::as_str)
        .unwrap_or_default();
    Ok(json!({ "id": f(raw) }))
}

/// `uri.parse` never fails on bad input: an unparseable URI is a normal result
/// with `kind: "invalid"` and a reason.
fn uri_parse(payload: &Value) -> Op {
    let raw = payload
        .get("raw")
        .and_then(Value::as_str)
        .unwrap_or_default();
    let r = uri::parse(raw);
    let kind = match r.kind {
        uri::Kind::Canonical => "canonical",
        uri::Kind::LegacyDve => "legacy_dve",
        uri::Kind::ContentPointer => "content_pointer",
        uri::Kind::Action => "action",
        uri::Kind::Invalid => "invalid",
    };
    Ok(json!({
        "kind": kind,
        "canonical": r.canonical,
        "id": r.id,
        "resource_type": r.resource_type,
        "path": r.path,
        "query": r.query,
        "legacy_dve": r.legacy_dve.map(|l| json!({
            "form": l.form, "id": l.id, "hash": l.hash, "name": l.name,
        })),
        "content_pointer": r.content_pointer.map(|c| json!({ "kind": c.kind, "hash": c.hash })),
        "action": r.action.map(|a| json!({
            "name": a.name, "query": a.query, "canonical": a.canonical,
        })),
        "reason": r.reason,
    }))
}

// ---- signing helpers (byte fields are base64; see bindings.rs for the
// existing marshal/sign/verify operations) ----

fn b64(value: impl AsRef<[u8]>) -> String {
    BASE64.encode(value)
}

fn core_err(e: crate::Error) -> BindingError {
    BindingError::from_sdk(e)
}

fn sign_parse_action_body(payload: &Value) -> Op {
    let a = signing::parse_action_body(&bytes(payload, "body_base64")?).map_err(core_err)?;
    Ok(json!({
        "schema_version": a.schema_version,
        "action": a.action,
        "sender": a.sender,
        "recipient": a.recipient.unwrap_or_default(),
        "amount": a.amount.unwrap_or_default(),
        "payload_base64": b64(a.payload.unwrap_or_default()),
        "timestamp_unix": a.timestamp_unix,
    }))
}

fn sign_parse_sequence(payload: &Value) -> Op {
    let sequence =
        signing::parse_sequence(&bytes(payload, "auth_info_base64")?).map_err(core_err)?;
    Ok(json!({ "sequence": sequence }))
}

fn sign_build_sign_doc(payload: &Value) -> Op {
    let request: signing::DirectSignRequest = payload_as(
        payload
            .get("request")
            .ok_or_else(|| invalid("request is required"))?,
    )?;
    let (body, auth_info, sign_doc) =
        signing::build_direct_sign_doc(&request, &bytes(payload, "public_key_base64")?)
            .map_err(core_err)?;
    Ok(json!({
        "body_base64": b64(body),
        "auth_info_base64": b64(auth_info),
        "sign_doc_base64": b64(sign_doc),
    }))
}

fn sign_marshal_tx_raw(payload: &Value) -> Op {
    let signatures: Vec<Vec<u8>> = payload
        .get("signatures_base64")
        .and_then(Value::as_array)
        .ok_or_else(|| invalid("signatures_base64 must be an array"))?
        .iter()
        .map(|v| {
            v.as_str()
                .ok_or_else(|| invalid("signatures_base64 entries must be strings"))
                .and_then(|s| {
                    BASE64
                        .decode(s)
                        .map_err(|e| invalid(format!("invalid signature base64: {e}")))
                })
        })
        .collect::<Result<_, _>>()?;
    let refs: Vec<&[u8]> = signatures.iter().map(Vec::as_slice).collect();
    let raw = signing::marshal_tx_raw(
        &bytes(payload, "body_base64")?,
        &bytes(payload, "auth_info_base64")?,
        &refs,
    );
    Ok(json!({ "bytes_base64": b64(raw) }))
}

fn sign_verify_message_payload(payload: &Value) -> Op {
    let signed = payload
        .get("signed")
        .ok_or_else(|| invalid("signed is required"))?;
    let now = payload
        .get("now_unix")
        .and_then(Value::as_u64)
        .ok_or_else(|| invalid("now_unix is required"))?;
    signing::verify_message_payload(
        &payload_as(signed)?,
        required_string(payload, "domain")?,
        required_string(payload, "purpose")?,
        required_string(payload, "chain_id")?,
        &bytes_or_empty(payload, "payload_base64")?,
        now,
    )
    .map(|_| json!({ "valid": true }))
    .map_err(core_err)
}

/// Like `bytes`, but an absent or empty field is an empty byte string.
fn bytes_or_empty(payload: &Value, field: &str) -> Result<Vec<u8>, BindingError> {
    match payload.get(field).and_then(Value::as_str) {
        None | Some("") => Ok(Vec::new()),
        Some(text) => BASE64
            .decode(text)
            .map_err(|e| invalid(format!("invalid {field} base64: {e}"))),
    }
}

fn sign_parse_message_envelope(payload: &Value) -> Op {
    let p = signing::parse_message_envelope(&bytes(payload, "bytes_base64")?).map_err(core_err)?;
    Ok(json!({
        "schema_version": p.schema_version,
        "domain": p.domain,
        "purpose": p.purpose,
        "chain_id": p.chain_id,
        "nonce": p.nonce,
        "issued_at_unix": p.issued_at_unix,
        "expires_at_unix": p.expires_at_unix,
        "payload_base64": b64(p.payload),
    }))
}

fn sign_public_key(payload: &Value) -> Op {
    let key = private_key(payload)?;
    let signing_key = k256::ecdsa::SigningKey::from_bytes((&key).into())
        .map_err(|e| BindingError::from_sdk(crate::Error::Crypto(e.to_string())))?;
    let public = signing_key.verifying_key().to_encoded_point(true);
    let public = public.as_bytes();
    Ok(json!({
        "public_key_base64": b64(public),
        "address": signing::knirv_address(public).map_err(core_err)?,
    }))
}

fn signed_json(s: &crate::signing::SignedMessageEnvelope) -> Value {
    json!({
        "envelope": s.envelope,
        "signature": s.signature,
        "public_key": s.public_key,
        "address": s.address,
    })
}

fn keys_generate_secp256k1(_payload: &Value) -> Op {
    let key = signing::generate_secp256k1_private_key();
    Ok(json!({ "private_key_base64": b64(key.as_slice()) }))
}

fn sign_registry_record(payload: &Value) -> Op {
    let key = private_key(payload)?;
    let chain_id = required_string(payload, "chain_id")?;
    let issued_at_unix = u64_field(payload, "issued_at_unix")?;
    let record: crate::signing::RegistryRecord = payload_as(
        payload
            .get("record")
            .ok_or_else(|| invalid("record is required"))?,
    )?;
    signing::sign_registry_record(&key, &chain_id, &record, issued_at_unix)
        .map(|s| signed_json(&s))
        .map_err(core_err)
}

fn verify_registry_record(payload: &Value) -> Op {
    let signed = payload_as::<crate::signing::SignedMessageEnvelope>(
        payload.get("signed").ok_or_else(|| invalid("signed is required"))?,
    )?;
    let expected_root_address = required_string(payload, "expected_root_address")?;
    let expected_root_registry_id = required_string(payload, "expected_root_registry_id")?;
    let now = now_unix(payload)? as u64;
    let record = signing::verify_registry_record(
        &signed,
        &expected_root_address,
        &expected_root_registry_id,
        now,
    )
    .map_err(core_err)?;
    Ok(json!({ "valid": true, "record": serde_json::to_value(record).unwrap() }))
}

fn sign_bond_hold(payload: &Value) -> Op {
    let key = private_key(payload)?;
    let root_registry_id = required_string(payload, "root_registry_id")?;
    let issued_at_unix = u64_field(payload, "issued_at_unix")?;
    let hold: crate::signing::BondHold = payload_as(
        payload.get("hold").ok_or_else(|| invalid("hold is required"))?,
    )?;
    signing::sign_bond_hold(&key, &root_registry_id, &hold, issued_at_unix)
        .map(|s| signed_json(&s))
        .map_err(core_err)
}

fn verify_bond_hold(payload: &Value) -> Op {
    let signed = payload_as::<crate::signing::SignedMessageEnvelope>(
        payload.get("signed").ok_or_else(|| invalid("signed is required"))?,
    )?;
    let root_registry_id = required_string(payload, "root_registry_id")?;
    let now = now_unix(payload)? as u64;
    let hold = signing::verify_bond_hold(&signed, &root_registry_id, now).map_err(core_err)?;
    Ok(json!({ "valid": true, "hold": serde_json::to_value(hold).unwrap() }))
}

fn sign_bond_release(payload: &Value) -> Op {
    let key = private_key(payload)?;
    let boot_node_chain_id = required_string(payload, "boot_node_chain_id")?;
    let issued_at_unix = u64_field(payload, "issued_at_unix")?;
    let release: crate::signing::BondRelease = payload_as(
        payload.get("release").ok_or_else(|| invalid("release is required"))?,
    )?;
    signing::sign_bond_release(&key, &boot_node_chain_id, &release, issued_at_unix)
        .map(|s| signed_json(&s))
        .map_err(core_err)
}

fn verify_bond_release(payload: &Value) -> Op {
    let signed = payload_as::<crate::signing::SignedMessageEnvelope>(
        payload.get("signed").ok_or_else(|| invalid("signed is required"))?,
    )?;
    let boot_node_chain_id = required_string(payload, "boot_node_chain_id")?;
    let now = now_unix(payload)? as u64;
    let release =
        signing::verify_bond_release(&signed, &boot_node_chain_id, now).map_err(core_err)?;
    Ok(json!({
        "valid": true,
        "release": serde_json::to_value(release).unwrap()
    }))
}

fn sign_bootnode_enroll_challenge(payload: &Value) -> Op {
    let key = private_key(payload)?;
    let chain_id = required_string(payload, "chain_id")?;
    let nonce = required_string(payload, "nonce")?;
    let issued_at_unix = u64_field(payload, "issued_at_unix")?;
    let expires_at_unix = u64_field(payload, "expires_at_unix")?;
    let operator = required_string(payload, "operator")?;
    // The Go/TypeScript bindings base64-encode the opaque claim bytes; decode them
    // here so the signed claim matches exactly what the caller supplied.
    let claims: Vec<u8> = payload
        .get("claims")
        .and_then(Value::as_str)
        .and_then(|s| BASE64.decode(s).ok())
        .unwrap_or_default();
    signing::sign_bootnode_enroll_challenge(
        &key,
        &chain_id,
        &nonce,
        issued_at_unix,
        expires_at_unix,
        &operator,
        &claims,
    )
    .map(|s| signed_json(&s))
    .map_err(core_err)
}

fn sign_bootnode_enroll_approval(payload: &Value) -> Op {
    let key = private_key(payload)?;
    let chain_id = required_string(payload, "chain_id")?;
    let nonce = required_string(payload, "nonce")?;
    let issued_at_unix = u64_field(payload, "issued_at_unix")?;
    let expires_at_unix = u64_field(payload, "expires_at_unix")?;
    let challenge_envelope = required_string(payload, "challenge_envelope")?;
    // The approval covers the boot-node public key as well as the challenge bytes.
    let boot_public_key = required_string(payload, "boot_public_key")?;
    signing::sign_bootnode_enroll_approval(
        &key,
        &chain_id,
        &nonce,
        issued_at_unix,
        expires_at_unix,
        &challenge_envelope,
        &boot_public_key,
    )
    .map(|s| signed_json(&s))
    .map_err(core_err)
}

fn verify_bootnode_enrollment(payload: &Value) -> Op {
    let enrollment: crate::signing::BootnodeEnrollment = payload_as(
        payload
            .get("enrollment")
            .ok_or_else(|| invalid("enrollment is required"))?,
    )?;
    let expected_root_public_key = required_string(payload, "expected_root_public_key")?;
    let expected_operator = required_string(payload, "expected_operator")?;
    // Cryptographic verification is pure. The host owns durable replay prevention:
    // it authenticates here, then persists the returned nonce through its own atomic
    // consume-if-absent store (Go/TS FileNonceStore). The core never mutates or
    // holds consumed-nonce state.
    let now = now_unix(payload)? as u64;
    // A verification rejection is an expected outcome of Verify, not an infrastructure
    // error: surface it as `valid: false` with a stable `code` (see
    // `BootnodeEnrollFailure`) so hosts return a clean `false` and can count reasons.
    match signing::verify_bootnode_enrollment_auth(
        &enrollment,
        &expected_root_public_key,
        &expected_operator,
        now,
    ) {
        Ok(nonce) => Ok(json!({ "valid": true, "nonce": nonce })),
        Err(failure) => Ok(json!({
            "valid": false,
            "nonce": "",
            "code": failure.code(),
            "message": failure.message(),
        })),
    }
}

fn address_encode_raw(payload: &Value) -> Op {
    let prefix = payload
        .get("prefix")
        .and_then(Value::as_str)
        .unwrap_or("knirv");
    signing::encode_address(&bytes(payload, "raw_base64")?, prefix)
        .map(|address| json!({ "address": address }))
        .map_err(core_err)
}

// ---- byte-based secrets operations: the host reads the file ----

#[cfg(feature = "secrets")]
fn file_bytes(payload: &Value) -> Result<Vec<u8>, BindingError> {
    bytes(payload, "data_base64")
}

/// Errors carry the file's path when the host supplies one, as the path-based
/// operations always did.
#[cfg(feature = "secrets")]
fn labelled<T>(payload: &Value, result: crate::Result<T>) -> Result<T, BindingError> {
    result.map_err(|error| {
        match payload
            .get("path")
            .and_then(Value::as_str)
            .filter(|p| !p.is_empty())
        {
            Some(path) => BindingError::from_sdk(match error {
                crate::Error::Crypto(m) => crate::Error::Crypto(format!("{path}: {m}")),
                crate::Error::Validation(m) => {
                    crate::Error::Validation(format!("parse {path}: {m}"))
                }
                other => other,
            }),
            None => BindingError::from_sdk(error),
        }
    })
}

/// The password or, when the host already ran scrypt, the key it derived from
/// `secrets.kdf_params`.
#[cfg(feature = "secrets")]
fn credential(payload: &Value) -> Result<(Vec<u8>, bool), BindingError> {
    match payload
        .get("derived_key_base64")
        .and_then(Value::as_str)
        .filter(|k| !k.is_empty())
    {
        Some(key) => Ok((
            BASE64
                .decode(key)
                .map_err(|e| invalid(format!("invalid derived_key_base64: {e}")))?,
            true,
        )),
        None => Ok((password(payload)?, false)),
    }
}

#[cfg(feature = "secrets")]
fn secret_of(bytes: &[u8], derived: bool) -> secrets::Secret<'_> {
    if derived {
        secrets::Secret::DerivedKey(bytes)
    } else {
        secrets::Secret::Password(bytes)
    }
}

/// `secrets.kdf_params`: the salt and scrypt cost a key file calls for.
#[cfg(feature = "secrets")]
fn kdf_params(payload: &Value) -> Op {
    let p = labelled(payload, secrets::kdf_params(&file_bytes(payload)?))?;
    Ok(json!({
        "salt_base64": BASE64.encode(p.salt),
        "log_n": p.log_n, "r": p.r, "p": p.p, "key_len": p.key_len,
    }))
}

/// `secrets.scrypt_derive`: scrypt over a password with an explicit cost, the
/// derivation a key file uses. `log_n` is 1..=20 and `key_len` is 32 (the AES-256
/// key size); the same parameters decrypt existing key files byte-for-byte.
#[cfg(feature = "secrets")]
fn scrypt_derive(payload: &Value) -> Op {
    // An empty password is a valid scrypt input (the KDF vectors include one), but
    // the field itself is required.
    let password = BASE64
        .decode(
            payload
                .get("password_base64")
                .and_then(Value::as_str)
                .ok_or_else(|| invalid("password_base64 is required"))?,
        )
        .map_err(|e| invalid(format!("invalid password_base64: {e}")))?;
    let salt = BASE64
        .decode(required_string(payload, "salt_base64")?)
        .map_err(|e| invalid(format!("invalid salt_base64: {e}")))?;
    let log_n = payload
        .get("log_n")
        .and_then(Value::as_u64)
        .filter(|n| (1..=20).contains(n))
        .ok_or_else(|| invalid("log_n must be between 1 and 20"))?;
    let r = payload
        .get("r")
        .and_then(Value::as_u64)
        .and_then(|v| u32::try_from(v).ok())
        .ok_or_else(|| invalid("r must be an unsigned 32-bit integer"))?;
    let p = payload
        .get("p")
        .and_then(Value::as_u64)
        .and_then(|v| u32::try_from(v).ok())
        .ok_or_else(|| invalid("p must be an unsigned 32-bit integer"))?;
    if payload.get("key_len").and_then(Value::as_u64) != Some(32) {
        return Err(invalid("key_len must be 32"));
    }
    let params = secrets::KdfParams {
        salt,
        log_n: log_n as u8,
        r,
        p,
        key_len: 32,
    };
    let key = secrets::derive_key(&password, &params).map_err(BindingError::from_sdk)?;
    Ok(json!({ "derived_key_base64": BASE64.encode(key) }))
}

#[cfg(feature = "secrets")]
fn decrypt_bytes(payload: &Value) -> Op {
    let (credential, derived) = credential(payload)?;
    let plaintext = labelled(
        payload,
        secrets::decrypt_with(&file_bytes(payload)?, secret_of(&credential, derived)),
    )?;
    Ok(json!({ "plaintext_base64": BASE64.encode(plaintext) }))
}

#[cfg(feature = "secrets")]
fn fields_bytes(payload: &Value) -> Op {
    let (credential, derived) = credential(payload)?;
    let fields = labelled(
        payload,
        secrets::decrypt_fields_with(&file_bytes(payload)?, secret_of(&credential, derived)),
    )?;
    serde_json::to_value(fields).map_err(|e| invalid(e.to_string()))
}

/// `secrets.bao_seal_key`: the OpenBao static-seal key of a key file.
#[cfg(feature = "secrets")]
fn bao_seal_key(payload: &Value) -> Op {
    let (credential, derived) = credential(payload)?;
    let seal = labelled(
        payload,
        secrets::bao_seal_key(&file_bytes(payload)?, secret_of(&credential, derived)),
    )?;
    Ok(json!({ "seal_base64": BASE64.encode(seal) }))
}

/// `secrets.signer_role`: which key-file identity a signer name stands for.
#[cfg(feature = "secrets")]
fn signer_role(payload: &Value) -> Op {
    let name = payload.get("name").and_then(Value::as_str).unwrap_or_default();
    let role = secrets::signer_role(name).map_err(BindingError::from_sdk)?;
    Ok(json!({ "role": role }))
}

/// `secrets.bao_signer_name`: the canonical OpenBao plugin identity (the
/// `knirv/sign/{direct,message}/<identity>` path) for a logical signer name.
#[cfg(feature = "secrets")]
fn bao_signer_name(payload: &Value) -> Op {
    let name = payload.get("name").and_then(Value::as_str).unwrap_or_default();
    let identity = secrets::bao_signer_name(name).map_err(BindingError::from_sdk)?;
    Ok(json!({ "name": identity }))
}

/// `secrets.raw_sign_validate`: validates a raw (registry-compatible compact)
/// signing request against the canonical contract — allowlisted purpose and a
/// 32-byte hex digest — before the Go/TS binding performs the Bao HTTP transport.
/// This is the single source of truth the bindings call so the allowlist cannot
/// drift; the OpenBao plugin enforces the same contract server-side as the outer
/// gate (OpenBao.md §4.6).
#[cfg(feature = "secrets")]
fn raw_sign_validate(payload: &Value) -> Op {
    let req = secrets::RawSignRequest {
        purpose: payload
            .get("purpose")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_string(),
        digest_hex: payload
            .get("digest_hex")
            .and_then(Value::as_str)
            .unwrap_or_default()
            .to_string(),
    };
    secrets::validate_raw_sign_request(&req).map_err(BindingError::from_sdk)?;
    Ok(json!({}))
}

#[cfg(feature = "secrets")]
fn open_bytes(payload: &Value) -> Op {
    let path = payload
        .get("path")
        .and_then(Value::as_str)
        .unwrap_or_default();
    let data = file_bytes(payload)?;
    let (credential, derived) = credential(payload)?;
    let secret = secret_of(&credential, derived);
    let value = if kind_of(payload)? == "root" {
        serde_json::to_value(labelled(
            payload,
            secrets::open_root_with(path, &data, secret),
        )?)
    } else {
        serde_json::to_value(labelled(
            payload,
            secrets::open_boot_with(path, &data, secret),
        )?)
    };
    value.map_err(|e| invalid(e.to_string()))
}

// ===== replication.* =====
//
// Verification outcomes are normal results (`{valid:false, code, message}`) so
// the bindings can map `code` to their own typed errors.

fn repl_head(payload: &Value, key: &str) -> Result<replication::Head, BindingError> {
    let raw = payload.get(key).cloned().unwrap_or(Value::Null);
    serde_json::from_value(raw).map_err(|e| BindingError::invalid(format!("{key}: {e}")))
}

fn repl_failure(f: replication::Failure) -> Value {
    json!({"valid": false, "code": f.code, "message": f.message})
}

fn repl_head_payload(payload: &Value) -> Op {
    let head = repl_head(payload, "head")?;
    let body = head
        .canonical()
        .map_err(|f| BindingError::invalid(f.message))?;
    Ok(json!({"payload_base64": BASE64.encode(body)}))
}

fn repl_head_hash(payload: &Value) -> Op {
    let head = repl_head(payload, "head")?;
    match head.hash() {
        Ok(hash) => Ok(json!({"valid": true, "hash": hash})),
        Err(f) => Ok(repl_failure(f)),
    }
}

fn repl_head_validate(payload: &Value) -> Op {
    let head = repl_head(payload, "head")?;
    match head.validate() {
        Ok(()) => Ok(json!({"valid": true})),
        Err(f) => Ok(repl_failure(f)),
    }
}

fn repl_compare(payload: &Value) -> Op {
    let local = repl_head(payload, "local")?;
    let next = repl_head(payload, "next")?;
    match replication::compare(&local, &next) {
        Ok(result) => Ok(json!({"valid": true, "result": result.as_str()})),
        Err(f) => Ok(json!({
            "valid": false, "result": "diverged", "code": f.code, "message": f.message
        })),
    }
}

fn repl_signed(payload: &Value) -> Result<crate::signing::SignedMessageEnvelope, BindingError> {
    let raw = payload.get("signed").cloned().unwrap_or(Value::Null);
    serde_json::from_value(raw).map_err(|e| BindingError::invalid(format!("signed: {e}")))
}

fn repl_verify_head(payload: &Value) -> Op {
    let signed = repl_signed(payload)?;
    let anchor = payload
        .get("trust_anchor")
        .and_then(Value::as_str)
        .unwrap_or_default();
    let now = payload.get("now_unix").and_then(Value::as_u64).unwrap_or(0);
    match replication::verify_head(&signed, anchor, now) {
        Ok(head) => Ok(json!({"valid": true, "head": head})),
        Err(f) => Ok(repl_failure(f)),
    }
}

fn repl_pull_payload(payload: &Value) -> Op {
    let raw = payload.get("request").cloned().unwrap_or(Value::Null);
    let request: replication::PullRequest =
        serde_json::from_value(raw).map_err(|e| BindingError::invalid(format!("request: {e}")))?;
    let body = serde_json::to_vec(&request)
        .map_err(|e| BindingError::invalid(format!("encode request: {e}")))?;
    Ok(json!({"payload_base64": BASE64.encode(body)}))
}

fn repl_verify_pull(payload: &Value) -> Op {
    let signed = repl_signed(payload)?;
    let allowed: Vec<String> = payload
        .get("allowed")
        .and_then(Value::as_array)
        .map(|a| {
            a.iter()
                .filter_map(|v| v.as_str().map(str::to_owned))
                .collect()
        })
        .unwrap_or_default();
    let now = payload.get("now_unix").and_then(Value::as_u64).unwrap_or(0);
    let skew = payload
        .get("skew_seconds")
        .and_then(Value::as_i64)
        .unwrap_or(0);
    match replication::verify_pull(&signed, &allowed, now, skew) {
        Ok(request) => Ok(json!({"valid": true, "request": request})),
        Err(f) => Ok(repl_failure(f)),
    }
}

fn evidence_events(payload: &Value) -> Result<&Vec<Value>, BindingError> {
    payload
        .get("events")
        .and_then(Value::as_array)
        .ok_or_else(|| BindingError::invalid("events must be an array"))
}

fn evidence_hashes(payload: &Value) -> Result<Vec<String>, BindingError> {
    payload
        .get("artifact_hashes")
        .and_then(Value::as_array)
        .ok_or_else(|| BindingError::invalid("artifact_hashes must be an array"))?
        .iter()
        .map(|hash| {
            hash.as_str()
                .map(str::to_owned)
                .ok_or_else(|| BindingError::invalid("artifact_hashes must be strings"))
        })
        .collect()
}

fn evidence_build(payload: &Value) -> Op {
    let (events, root) = crate::evidence::kinds::build_checked(evidence_events(payload)?)
        .map_err(BindingError::invalid)?;
    Ok(json!({ "events": events, "root": root }))
}

fn evidence_verify(payload: &Value) -> Op {
    let events = serde_json::to_string(evidence_events(payload)?)
        .map_err(|error| BindingError::invalid(error.to_string()))?;
    let expected_root = payload.get("expected_root").and_then(Value::as_str).unwrap_or_default();
    serde_json::from_str(&crate::evidence::kinds::verify_checked(&events, expected_root))
        .map_err(|error| BindingError::invalid(error.to_string()))
}

/// `evidence.validate_event_payload`: `{kind, payload}` -> `{valid}` or
/// `{valid: false, error}`. Accepts any key order; refuses a kind the bundle does not name.
fn evidence_validate_event_payload(payload: &Value) -> Op {
    let kind = required_string(payload, "kind")?;
    Ok(match crate::evidence::kinds::check_event(kind, payload.get("payload")) {
        Ok(()) => json!({ "valid": true }),
        Err(error) => json!({ "valid": false, "error": error }),
    })
}

fn evidence_merkle_root(payload: &Value) -> Op {
    Ok(json!({ "root": crate::evidence::eventlog::artifact_merkle_root(&evidence_hashes(payload)?) }))
}

fn evidence_verify_merkle(payload: &Value) -> Op {
    let root = crate::evidence::eventlog::artifact_merkle_root(&evidence_hashes(payload)?);
    let expected = required_string(payload, "expected_root")?;
    Ok(json!({ "valid": root.eq_ignore_ascii_case(expected.trim()), "root": root }))
}

/// A refused key or signature is a result, not an error: `{"valid":false,"code":…}`.
#[cfg(feature = "ed25519")]
fn key_verdict(result: Result<(), crate::evidence::Ed25519Failure>) -> Value {
    match result {
        Ok(()) => json!({ "valid": true }),
        Err(f) => json!({ "valid": false, "code": f.code(), "message": f.message() }),
    }
}

/// `evidence.ed25519_verify`: `{public_key_base64, message_base64, signature_base64}`.
/// The message is the signed bytes (the bundle's claim JSON), base64 so the
/// binding carries it exactly. Keys and signatures are standard base64; an
/// empty or missing one is refused as a verdict, not a binding error.
#[cfg(feature = "ed25519")]
fn evidence_ed25519_verify(payload: &Value) -> Op {
    let message = BASE64
        .decode(required_string(payload, "message_base64")?)
        .map_err(|e| invalid(format!("invalid message_base64: {e}")))?;
    let key = str_field(payload, "public_key_base64");
    let signature = str_field(payload, "signature_base64");
    Ok(key_verdict(crate::evidence::ed25519_verify(key, &message, signature)))
}

/// `evidence.ed25519_public_key`: `{public_key_base64}`; returns the checked key
/// in canonical base64 when it is a valid Ed25519 point.
#[cfg(feature = "ed25519")]
fn evidence_ed25519_public_key(payload: &Value) -> Op {
    let key = str_field(payload, "public_key_base64");
    Ok(match crate::evidence::ed25519_public_key(key) {
        Ok(canonical) => json!({ "valid": true, "public_key_base64": canonical }),
        Err(f) => key_verdict(Err(f)),
    })
}

/// `evidence.ed25519_public_from_seed`: `{seed_base64}` -> `{public_key_base64}`.
/// A malformed or wrong-length seed is a binding error (the host's bug, not a verdict).
#[cfg(feature = "ed25519")]
fn evidence_ed25519_public_from_seed(payload: &Value) -> Op {
    let seed = str_field(payload, "seed_base64");
    let key = crate::evidence::ed25519_public_from_seed(seed)
        .map_err(|f| invalid(f.message()))?;
    Ok(json!({ "public_key_base64": key }))
}

/// `evidence.ed25519_sign`: `{seed_base64, message_base64}` -> `{signature_base64}`.
#[cfg(feature = "ed25519")]
fn evidence_ed25519_sign(payload: &Value) -> Op {
    let seed = str_field(payload, "seed_base64");
    let message = BASE64
        .decode(required_string(payload, "message_base64")?)
        .map_err(|e| invalid(format!("invalid message_base64: {e}")))?;
    let signature = crate::evidence::ed25519_sign(seed, &message)
        .map_err(|f| invalid(f.message()))?;
    Ok(json!({ "signature_base64": signature }))
}

/// `evidence.ed25519_key_id`: `{public_key_base64}` -> `{key_id}`.
#[cfg(feature = "ed25519")]
fn evidence_ed25519_key_id(payload: &Value) -> Op {
    let key = str_field(payload, "public_key_base64");
    let key_id = crate::evidence::ed25519_key_id(key).map_err(|f| invalid(f.message()))?;
    Ok(json!({ "key_id": key_id }))
}

/// `evidence.sha256`: `{data_base64}` -> `{digest: "sha256:<hex>", hex}`.
///
/// The empty string is valid input (the digest of zero bytes, pinned in
/// `testvectors/evidence/signing_v1.json`), so it is accepted. A missing or
/// non-string `data_base64` is still refused: every binding caller sends the key,
/// so its absence is a caller bug, not an empty message.
fn evidence_sha256(payload: &Value) -> Op {
    let encoded = payload
        .get("data_base64")
        .and_then(Value::as_str)
        .ok_or_else(|| invalid("data_base64 must be a string"))?;
    let data = BASE64
        .decode(encoded)
        .map_err(|e| invalid(format!("invalid data_base64: {e}")))?;
    let digest = crate::evidence::sha256_digest(&data);
    let hex = digest.trim_start_matches("sha256:").to_owned();
    Ok(json!({ "digest": digest, "hex": hex }))
}

/// `evidence.signing_message`: `{claim: {schema_version, session_id, dve_id,
/// user_id, project_id, policy_hash, eventlog_root, artifact_merkle_root,
/// workspace_base_hash, workspace_final_hash, event_bundle_root?}}` -> `{message_base64}`.
/// The bytes an evidence signature covers (see `crate::evidence::signing_message`).
fn evidence_signing_message(payload: &Value) -> Op {
    let claim: crate::evidence::SigningClaim = serde_json::from_value(
        payload.get("claim").cloned().unwrap_or_else(|| json!({})),
    )
    .map_err(|e| invalid(format!("claim: {e}")))?;
    Ok(json!({ "message_base64": BASE64.encode(crate::evidence::signing_message(&claim)) }))
}

/// `mldsa.ml_dsa65_verify`: `{public_key_base64, message_base64, context_base64,
/// signature_base64}`; returns `{"valid":true}` or `{"valid":false,"code","message"}`.
/// A key or signature the core refuses (wrong length or form) is a verdict, not a
/// binding error. Malformed base64 in any of the four fields is a binding error
/// (`invalid`, naming the field), the same as `message_base64` and
/// `context_base64`. An absent field is the empty value.
#[cfg(feature = "mldsa")]
fn mldsa_verify(payload: &Value) -> Op {
    let message = BASE64
        .decode(required_or_empty(payload, "message_base64"))
        .map_err(|e| invalid(format!("invalid message_base64: {e}")))?;
    let context = BASE64
        .decode(required_or_empty(payload, "context_base64"))
        .map_err(|e| invalid(format!("invalid context_base64: {e}")))?;
    let public_key = BASE64
        .decode(required_or_empty(payload, "public_key_base64"))
        .map_err(|e| invalid(format!("invalid public_key_base64: {e}")))?;
    let signature = BASE64
        .decode(required_or_empty(payload, "signature_base64"))
        .map_err(|e| invalid(format!("invalid signature_base64: {e}")))?;
    Ok(match crate::mldsa::ml_dsa65_verify_detail(&public_key, &message, &context, &signature) {
        Ok(()) => json!({ "valid": true }),
        Err(f) => json!({ "valid": false, "code": f.code(), "message": f.message() }),
    })
}

/// `mldsa.ml_dsa65_public_key`: `{seed_base64}`; returns `{"public_key_base64"}`
/// (1952 bytes, FIPS 204 KeyGen from a 32-byte seed).
#[cfg(feature = "mldsa")]
fn mldsa_public_key(payload: &Value) -> Op {
    let seed = decode_base64_field(payload, "seed_base64")?;
    let pk = crate::mldsa::ml_dsa65_public_key(&seed).map_err(mldsa_error)?;
    Ok(json!({ "public_key_base64": BASE64.encode(pk) }))
}

/// `mldsa.ml_dsa65_sign`: `{seed_base64, message_base64, context_base64}`; returns
/// `{"signature_base64"}` from the deterministic FIPS 204 signing variant.
#[cfg(feature = "mldsa")]
fn mldsa_sign(payload: &Value) -> Op {
    let seed = decode_base64_field(payload, "seed_base64")?;
    let message = BASE64
        .decode(required_or_empty(payload, "message_base64"))
        .map_err(|e| invalid(format!("invalid message_base64: {e}")))?;
    let context = BASE64
        .decode(required_or_empty(payload, "context_base64"))
        .map_err(|e| invalid(format!("invalid context_base64: {e}")))?;
    let sig = crate::mldsa::ml_dsa65_sign(&seed, &message, &context).map_err(mldsa_error)?;
    Ok(json!({ "signature_base64": BASE64.encode(sig) }))
}

#[cfg(feature = "mldsa")]
fn required_or_empty<'a>(payload: &'a Value, field: &str) -> &'a str {
    payload.get(field).and_then(Value::as_str).unwrap_or_default()
}

#[cfg(feature = "mldsa")]
fn decode_base64_field(payload: &Value, field: &str) -> Result<Vec<u8>, BindingError> {
    BASE64
        .decode(required_or_empty(payload, field))
        .map_err(|e| invalid(format!("invalid {field}: {e}")))
}

#[cfg(feature = "mldsa")]
fn mldsa_error(f: crate::mldsa::MlDsaFailure) -> BindingError {
    invalid(format!("{}: {}", f.code(), f.message()))
}

#[cfg(feature = "mldsa")]
fn str_field<'a>(payload: &'a Value, field: &str) -> &'a str {
    payload.get(field).and_then(Value::as_str).unwrap_or_default()
}

#[cfg(all(test, feature = "mldsa"))]
mod mldsa_binding_tests {
    use super::*;
    use crate::bindings::BindingErrorCode;

    fn verify(fields: Value) -> Op {
        dispatch_portable("mldsa.ml_dsa65_verify", &fields).expect("operation is registered")
    }

    // Every field is valid base64 except the one under test, so the only
    // possible refusal is the malformed field itself.
    fn with_field(field: &str, value: &str) -> Value {
        let mut payload = json!({
            "public_key_base64": "",
            "message_base64": "",
            "context_base64": "",
            "signature_base64": "",
        });
        payload[field] = json!(value);
        payload
    }

    #[test]
    fn malformed_base64_is_a_binding_error_in_every_field() {
        for field in [
            "public_key_base64",
            "message_base64",
            "context_base64",
            "signature_base64",
        ] {
            let err = verify(with_field(field, "!!!not base64!!!"))
                .expect_err(&format!("{field}: malformed base64 must be an error"));
            assert_eq!(err.code, BindingErrorCode::InvalidArgument, "{field}");
            assert!(
                err.message.contains(field),
                "{field}: message should name the field, got {:?}",
                err.message
            );
        }
    }

    #[test]
    fn well_formed_but_wrong_length_key_is_still_a_verdict() {
        // Valid base64 that decodes to zero bytes is a refused key, not an error.
        let out = verify(with_field("public_key_base64", "")).expect("verdict, not error");
        assert_eq!(out["valid"], json!(false));
        assert_eq!(out["code"], json!("public_key_length"));
    }

    #[test]
    fn absent_fields_are_refused_as_verdicts() {
        let out = verify(json!({})).expect("absent fields are empty, not a binding error");
        assert_eq!(out["valid"], json!(false));
        assert_eq!(out["code"], json!("public_key_length"));
    }
}

#[cfg(test)]
mod evidence_sha256_op_tests {
    use super::*;
    use crate::bindings::BindingErrorCode;

    fn fixture() -> Value {
        let path = format!(
            "{}/../testvectors/evidence/signing_v1.json",
            env!("CARGO_MANIFEST_DIR")
        );
        serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap()
    }

    fn sha256(payload: Value) -> Op {
        dispatch_portable("evidence.sha256", &payload).expect("operation is registered")
    }

    #[test]
    fn empty_input_is_accepted_and_digests_zero_bytes() {
        let out = sha256(json!({ "data_base64": "" })).expect("empty input is valid");
        assert_eq!(
            out["digest"],
            json!("sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
        );
        assert_eq!(
            out["hex"],
            json!("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
        );
    }

    #[test]
    fn vector_file_sha256_cases_match_through_the_op() {
        let cases = fixture()["sha256"]
            .as_array()
            .cloned()
            .expect("sha256 cases");
        assert!(!cases.is_empty());
        for case in cases {
            let name = case["name"].as_str().unwrap();
            let out = sha256(json!({ "data_base64": case["data_base64"] }))
                .unwrap_or_else(|e| panic!("{name}: {e:?}"));
            assert_eq!(out["digest"], case["digest"], "{name}");
            let hex = case["digest"]
                .as_str()
                .unwrap()
                .trim_start_matches("sha256:");
            assert_eq!(out["hex"], json!(hex), "{name}");
        }
    }

    #[test]
    fn missing_or_non_string_field_is_still_a_binding_error() {
        for payload in [
            json!({}),
            json!({ "data_base64": null }),
            json!({ "data_base64": 7 }),
        ] {
            let err = sha256(payload.clone()).expect_err(&format!("{payload} must be refused"));
            assert_eq!(err.code, BindingErrorCode::InvalidArgument, "{payload}");
            assert!(
                err.message.contains("data_base64"),
                "{payload}: {:?}",
                err.message
            );
        }
    }

    #[test]
    fn malformed_base64_is_a_binding_error() {
        let err = sha256(json!({ "data_base64": "!!!" })).expect_err("malformed base64");
        assert_eq!(err.code, BindingErrorCode::InvalidArgument);
    }
}

// ---- relay end-to-end encryption (T-669 P1, core/src/relay_e2e.rs). Additive: BINDING_API_VERSION stays 1. ----

#[cfg(feature = "relay-e2e")]
fn relay_e2e_portable(operation: &str, payload: &Value) -> Option<Op> {
    Some(match operation {
        "relay_e2e.keypair" => relay_keypair(payload),
        "relay_e2e.shared_secret" => relay_shared_secret(payload),
        "relay_e2e.derive_keys" => relay_derive_keys(payload),
        "relay_e2e.seal" => relay_seal(payload),
        "relay_e2e.open" => relay_open(payload),
        "relay_e2e.pin_peer_key" => relay_pin_peer_key(payload),
        _ => return None,
    })
}

#[cfg(not(feature = "relay-e2e"))]
fn relay_e2e_portable(_: &str, _: &Value) -> Option<Op> {
    None
}

#[cfg(feature = "relay-e2e")]
fn hex_bytes(payload: &Value, field: &str) -> Result<Vec<u8>, BindingError> {
    hex::decode(required_string(payload, field)?).map_err(|e| invalid(format!("invalid {field} hex: {e}")))
}

/// Host supplies `private_key` (32 bytes from its CSPRNG); returns it with the derived X25519 public key.
#[cfg(feature = "relay-e2e")]
fn relay_keypair(payload: &Value) -> Op {
    let private = hex32(payload, "private_key")?;
    let public = relay_e2e::public_key(&private);
    Ok(json!({ "private_key": hex::encode(private), "public_key": hex::encode(public) }))
}

#[cfg(feature = "relay-e2e")]
fn relay_shared_secret(payload: &Value) -> Op {
    let my = hex32(payload, "my_private")?;
    let peer = hex32(payload, "peer_public")?;
    let secret = relay_e2e::shared_secret(&my, &peer).map_err(BindingError::from_sdk)?;
    Ok(json!({ "shared_secret": hex::encode(secret) }))
}

#[cfg(feature = "relay-e2e")]
fn relay_derive_keys(payload: &Value) -> Op {
    let secret = hex32(payload, "shared_secret")?;
    let pairing = required_string(payload, "pairing_id")?;
    let keys = relay_e2e::derive_direction_keys(&secret, pairing).map_err(BindingError::from_sdk)?;
    Ok(json!({ "cli_to_ctrl": hex::encode(keys.cli_to_ctrl), "ctrl_to_cli": hex::encode(keys.ctrl_to_cli) }))
}

#[cfg(feature = "relay-e2e")]
fn relay_binding<'a>(payload: &'a Value) -> Result<relay_e2e::FrameBinding<'a>, BindingError> {
    let seq = payload.get("seq").and_then(Value::as_u64).ok_or_else(|| invalid("seq is required"))?;
    Ok(relay_e2e::FrameBinding {
        pairing_id: required_string(payload, "pairing_id")?,
        capability: required_string(payload, "capability")?,
        seq,
    })
}

#[cfg(feature = "relay-e2e")]
fn relay_seal(payload: &Value) -> Op {
    let key = hex32(payload, "key")?;
    let plaintext = hex_bytes(payload, "plaintext")?;
    let binding = relay_binding(payload)?;
    let ct = relay_e2e::seal_frame(&key, &binding, &plaintext).map_err(BindingError::from_sdk)?;
    Ok(json!({ "ciphertext": hex::encode(ct) }))
}

#[cfg(feature = "relay-e2e")]
fn relay_open(payload: &Value) -> Op {
    let key = hex32(payload, "key")?;
    let ciphertext = hex_bytes(payload, "ciphertext")?;
    let binding = relay_binding(payload)?;
    let pt = relay_e2e::open_frame(&key, &binding, &ciphertext).map_err(BindingError::from_sdk)?;
    Ok(json!({ "plaintext": hex::encode(pt) }))
}

/// `pins` in, `pins` out: the caller owns the pin state. A refusal is an error response.
#[cfg(feature = "relay-e2e")]
fn relay_pin_peer_key(payload: &Value) -> Op {
    let mut pins = std::collections::BTreeMap::new();
    if let Some(map) = payload.get("pins").and_then(Value::as_object) {
        for (pairing, value) in map {
            let raw = hex::decode(value.as_str().ok_or_else(|| invalid("pin must be a hex string"))?)
                .map_err(|e| invalid(format!("invalid pin hex: {e}")))?;
            let key: [u8; 32] = raw.try_into().map_err(|_| invalid("pin must be 32 bytes"))?;
            pins.insert(pairing.clone(), key);
        }
    }
    let incoming = hex32(payload, "incoming_e2e_public_key")?;
    let signature_valid = payload.get("signature_valid").and_then(Value::as_bool);
    relay_e2e::pin_peer_key(&mut pins, required_string(payload, "pairing_id")?, &incoming, signature_valid)
        .map_err(BindingError::from_sdk)?;
    let out: serde_json::Map<String, Value> = pins.iter().map(|(k, v)| (k.clone(), Value::String(hex::encode(v)))).collect();
    Ok(json!({ "pins": out }))
}
