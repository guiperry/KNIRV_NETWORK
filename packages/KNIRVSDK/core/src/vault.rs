//! Vault crypto for the controller wallet: BIP-39 mnemonics, SLIP-10 secp256k1
//! derivation, the `knirv-vault-v2.` Argon2id + AES-256-GCM envelope, and
//! signing with derived keys. This is the Rust implementation of what
//! `KNIRV_CORP/packages/controller/src/react-app/wasm/vaultCrypto.worker.ts`
//! used to do in JavaScript; `testvectors/vault/vectors.json` (captured from that
//! worker) pins bit-for-bit compatibility.
//!
//! Secrets (seed, private keys, derived keys, passwords, mnemonics) live in
//! [`Zeroizing`] containers and never appear in a response. The code is
//! deterministic and has no imports: the host supplies every random value
//! (entropy, salt, nonce, session id) and timestamp as input.

use crate::signing::{self, DirectSignRequest, MessageEnvelope};
use aes_gcm::{
    aead::{Aead, KeyInit},
    Aes256Gcm, Nonce,
};
use argon2::{Algorithm, Argon2, Params, Version};
use base64::{engine::general_purpose::STANDARD as BASE64, Engine as _};
use hmac::{Hmac, Mac};
use k256::{
    ecdsa::SigningKey,
    elliptic_curve::ff::PrimeField,
    FieldBytes, Scalar,
};
use ripemd::Ripemd160;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use sha2::{Digest, Sha256, Sha512};
use std::collections::HashMap;
use zeroize::{Zeroize, Zeroizing};

pub const ENVELOPE_PREFIX: &str = "knirv-vault-v2.";
/// The account path; `i` is replaced by the account index.
pub const HD_PATH: &str = "m/44'/118'/0'/0/i";
const SALT_BYTES: usize = 16;
const NONCE_BYTES: usize = 12;
const KEY_BYTES: usize = 32;
const OPS_LIMIT: u32 = 3;
const MEM_LIMIT_KIB: u32 = 64 * 1024;

type Result<T> = std::result::Result<T, String>;

#[derive(Serialize, Deserialize)]
struct Kdf {
    name: String,
    output_length: u32,
    ops_limit: u32,
    mem_limit_kib: u32,
}

/// Field order is the serialized order and must not change: it is part of the
/// stored format.
#[derive(Serialize, Deserialize)]
struct Envelope {
    version: u32,
    migration_version: u32,
    algorithm: String,
    kdf: Kdf,
    salt: String,
    nonce: String,
    ciphertext: String,
    created_at: String,
}

type Secret = Zeroizing<Vec<u8>>;

/// Open sessions, each holding only a seed.
#[derive(Default)]
pub struct Vault {
    sessions: HashMap<String, Secret>,
}

fn b64(bytes: &[u8]) -> String {
    BASE64.encode(bytes)
}

fn un_b64(value: &str, what: &str) -> Result<Vec<u8>> {
    BASE64.decode(value).map_err(|_| format!("{what} is not valid base64"))
}

fn field<'a>(payload: &'a Value, name: &str) -> Result<&'a str> {
    payload
        .get(name)
        .and_then(Value::as_str)
        .ok_or_else(|| format!("{name} must be a string"))
}

fn bytes_field(payload: &Value, name: &str, len: usize) -> Result<Vec<u8>> {
    let bytes = un_b64(field(payload, name)?, name)?;
    if bytes.len() != len {
        return Err(format!("{name} must be {len} bytes"));
    }
    Ok(bytes)
}

fn normalise_mnemonic(raw: &str) -> Zeroizing<String> {
    Zeroizing::new(raw.split_whitespace().collect::<Vec<_>>().join(" "))
}

fn seed_from_mnemonic(mnemonic: &str) -> Result<Secret> {
    let parsed = bip39::Mnemonic::parse_in_normalized(bip39::Language::English, mnemonic)
        .map_err(|e| match e {
            bip39::Error::InvalidChecksum => "Invalid mnemonic checksum".to_owned(),
            bip39::Error::UnknownWord(_) => "Mnemonic contains invalid word".to_owned(),
            bip39::Error::BadWordCount(_) => "Invalid mnemonic word count".to_owned(),
            other => other.to_string(),
        })?;
    Ok(Zeroizing::new(parsed.to_seed_normalized("").to_vec()))
}

// ---- SLIP-10 secp256k1 ------------------------------------------------------

fn hmac512(key: &[u8], data: &[&[u8]]) -> Zeroizing<[u8; 64]> {
    let mut mac = <Hmac<Sha512> as Mac>::new_from_slice(key).expect("HMAC takes any key length");
    for part in data {
        mac.update(part);
    }
    let mut out = Zeroizing::new([0u8; 64]);
    out.copy_from_slice(&mac.finalize().into_bytes());
    out
}

fn parse_path(path: &str) -> Result<Vec<(u32, bool)>> {
    path.split('/')
        .filter(|part| !part.is_empty() && *part != "m")
        .map(|part| {
            let hardened = part.ends_with('\'');
            let digits = part.trim_end_matches('\'');
            let value: u32 = digits.parse().map_err(|_| format!("Invalid HD path segment: {part}"))?;
            if value >= 1 << 31 {
                return Err(format!("Invalid HD path segment: {part}"));
            }
            Ok((value, hardened))
        })
        .collect()
}

/// SLIP-10 `derivePath` for secp256k1.
fn derive_private_key(seed: &[u8], path: &[(u32, bool)]) -> Result<Zeroizing<[u8; 32]>> {
    let mut node = hmac512(b"Bitcoin seed", &[seed]);
    for &(index, hardened) in path {
        let mut key = Zeroizing::new([0u8; 32]);
        key.copy_from_slice(&node[..32]);
        let child_index = if hardened { index | 1 << 31 } else { index }.to_be_bytes();
        let next = if hardened {
            hmac512(&node[32..], &[&[0], &key[..], &child_index])
        } else {
            let public = SigningKey::from_bytes(FieldBytes::from_slice(&key[..]))
                .map_err(|e| e.to_string())?
                .verifying_key()
                .to_encoded_point(true);
            hmac512(&node[32..], &[public.as_bytes(), &child_index])
        };
        let il = Option::<Scalar>::from(Scalar::from_repr(*FieldBytes::from_slice(&next[..32])))
            .ok_or("SLIP-10 derivation produced an invalid key")?;
        let parent = Option::<Scalar>::from(Scalar::from_repr(*FieldBytes::from_slice(&key[..])))
            .ok_or("SLIP-10 derivation produced an invalid key")?;
        let child = il + parent;
        if bool::from(child.is_zero()) {
            return Err("SLIP-10 derivation produced an invalid key".into());
        }
        let mut child_bytes = Zeroizing::new([0u8; 32]);
        child_bytes.copy_from_slice(&child.to_bytes());
        node = {
            let mut merged = Zeroizing::new([0u8; 64]);
            merged[..32].copy_from_slice(&child_bytes[..]);
            merged[32..].copy_from_slice(&next[32..]);
            merged
        };
    }
    let mut out = Zeroizing::new([0u8; 32]);
    out.copy_from_slice(&node[..32]);
    Ok(out)
}

fn account_key(seed: &[u8], index: u32) -> Result<Zeroizing<[u8; 32]>> {
    derive_private_key(seed, &parse_path(&HD_PATH.replace('i', &index.to_string()))?)
}

/// `knirv` bech32 address of a compressed secp256k1 public key.
pub fn address_from_public_key(public_key: &[u8]) -> Result<String> {
    let hash = Ripemd160::digest(Sha256::digest(public_key));
    let hrp = bech32::Hrp::parse("knirv").map_err(|e| e.to_string())?;
    bech32::encode::<bech32::Bech32>(hrp, &hash).map_err(|e| e.to_string())
}

fn public_key(private_key: &[u8; 32]) -> Result<Vec<u8>> {
    let key = SigningKey::from_bytes(FieldBytes::from_slice(private_key)).map_err(|e| e.to_string())?;
    Ok(key.verifying_key().to_encoded_point(true).as_bytes().to_vec())
}

// ---- the envelope -----------------------------------------------------------

fn kdf_key(password: &[u8], salt: &[u8]) -> Result<Zeroizing<[u8; KEY_BYTES]>> {
    let params = Params::new(MEM_LIMIT_KIB, OPS_LIMIT, 1, Some(KEY_BYTES)).map_err(|e| e.to_string())?;
    let mut key = Zeroizing::new([0u8; KEY_BYTES]);
    // Allocation failure here must surface as an error, never as weaker
    // parameters: the envelope pins them.
    Argon2::new(Algorithm::Argon2id, Version::V0x13, params)
        .hash_password_into(password, salt, &mut key[..])
        .map_err(|e| format!("key derivation failed: {e}"))?;
    Ok(key)
}

fn seal(payload: &[u8], password: &str, salt: &[u8], nonce: &[u8], created_at: &str) -> Result<String> {
    if password.is_empty() {
        return Err("Vault password is required".into());
    }
    let key = kdf_key(password.as_bytes(), salt)?;
    let cipher = Aes256Gcm::new_from_slice(&key[..]).map_err(|e| e.to_string())?;
    let ciphertext = cipher
        .encrypt(Nonce::from_slice(nonce), payload)
        .map_err(|_| "encryption failed".to_owned())?;
    let envelope = Envelope {
        version: 2,
        migration_version: 1,
        algorithm: "argon2id+aes-256-gcm".into(),
        kdf: Kdf {
            name: "argon2id".into(),
            output_length: KEY_BYTES as u32,
            ops_limit: OPS_LIMIT,
            mem_limit_kib: MEM_LIMIT_KIB,
        },
        salt: b64(salt),
        nonce: b64(nonce),
        ciphertext: b64(&ciphertext),
        created_at: created_at.to_owned(),
    };
    let json = serde_json::to_vec(&envelope).map_err(|e| e.to_string())?;
    Ok(format!("{ENVELOPE_PREFIX}{}", b64(&json)))
}

fn open(serialized: &str, password: &str) -> Result<Zeroizing<Vec<u8>>> {
    let body = serialized
        .strip_prefix(ENVELOPE_PREFIX)
        .ok_or("Invalid vault envelope")?;
    let envelope: Envelope = BASE64
        .decode(body)
        .ok()
        .and_then(|bytes| serde_json::from_slice(&bytes).ok())
        .ok_or("Invalid vault envelope")?;
    if envelope.version != 2
        || envelope.migration_version != 1
        || envelope.algorithm != "argon2id+aes-256-gcm"
        || envelope.kdf.name != "argon2id"
    {
        return Err("Unsupported vault envelope".into());
    }
    if envelope.kdf.output_length as usize != KEY_BYTES
        || envelope.kdf.ops_limit != OPS_LIMIT
        || envelope.kdf.mem_limit_kib != MEM_LIMIT_KIB
    {
        return Err("Unsupported vault KDF parameters".into());
    }
    let salt = BASE64.decode(&envelope.salt).map_err(|_| "Invalid vault envelope")?;
    let nonce = BASE64.decode(&envelope.nonce).map_err(|_| "Invalid vault envelope")?;
    if salt.len() != SALT_BYTES || nonce.len() != NONCE_BYTES {
        return Err("Invalid vault envelope parameters".into());
    }
    let ciphertext = BASE64.decode(&envelope.ciphertext).map_err(|_| "Invalid vault envelope")?;
    let key = kdf_key(password.as_bytes(), &salt)?;
    let cipher = Aes256Gcm::new_from_slice(&key[..]).map_err(|e| e.to_string())?;
    cipher
        .decrypt(Nonce::from_slice(&nonce), ciphertext.as_slice())
        .map(Zeroizing::new)
        .map_err(|_| "Incorrect password or unreadable vault".into())
}

// ---- Cortex identity (T-224 S1) ---------------------------------------------
//
// The Cortex identity is the controller account key (OQ-18 B): no new
// derivation path. The `.cortex` file reuses the keyfile envelope (scrypt +
// AES-256-GCM over `EncryptedCortexFile`, see secrets.rs), wrapped twice
// (OQ-19 B): the inner layer under K_seed = HKDF-SHA256(seed), the outer layer
// under the user passphrase (the vault password, R1). The private key never
// leaves this module: the operations return the Cortex ID, the public key and
// the sealed bytes only.

/// Info string of K_seed, the seed-derived inner wrap key (pinned, N3).
pub const CORTEX_SEED_INFO: &[u8] = b"knirv.cortex.v1";
/// Magic prefix of the two-wrap payload (N2): the outer wrap's plaintext is
/// this prefix followed by the inner `EncryptedCortexFile`. A one-wrap file
/// (the CLI's) holds a `CortexFileContentProto` there instead, so the CLI can
/// name a two-wrap file instead of failing a proto parse.
pub const CORTEX_TWO_WRAP_MAGIC: &[u8] = b"knirv.cortex.two-wrap.v1";
/// Content schema version this reader accepts (Go `CortexSchemaVersion`).
const CORTEX_SCHEMA_VERSION: u64 = 1;
/// Key format of the Cortex identity keypair (OQ-18 B: the secp256k1 account key).
const CORTEX_KEY_FORMAT: &str = "secp256k1";
/// The `.cortex` envelope reuses the keyfile scrypt cost (secrets.rs: N=2^15,
/// r=8, p=1, 32-byte key). Kept here because `vault` alone has no scrypt yet;
/// S4 adds the small `cortex-envelope` feature.
#[cfg(feature = "secrets")]
const CORTEX_SCRYPT_LOG_N: u8 = 15;
#[cfg(feature = "secrets")]
const CORTEX_SCRYPT_R: u32 = 8;
#[cfg(feature = "secrets")]
const CORTEX_SCRYPT_P: u32 = 1;
/// Sealing needs scrypt. Until S4's `cortex-envelope` feature exists, the
/// `secrets` feature provides it; the browser module (vault only) refuses.
#[cfg(not(feature = "secrets"))]
const CORTEX_ENVELOPE_HOLD: &str = "cortex: the cortex-envelope feature is not enabled in this build (S4)";

/// T-224 S1b: the purposes `cortex.sign_msg` signs under the `knirv.cortex` domain.
/// The list is FIXED here, in code: nothing outside this build can add to it, and
/// every other purpose is refused. These are the only Cortex messages the controller
/// signs with the account key (SUP 17:25): the relay ticket request (I1b), the Cortex
/// registration, the record write (F2/consent) and, from SUP 20:11, the owner's
/// supervision confirmation (T-266 K3: the controller signs it here, the CLI only
/// carries the signed confirm and holds no Cortex or owner key).
pub const CORTEX_SIGN_PURPOSES: [&str; 4] = [
    "relay-ticket-request",
    "cortex-register",
    "record-write",
    "supervision-owner-confirmation",
];
/// Longest validity window of a signed Cortex message, in seconds.
pub const CORTEX_SIGN_MAX_WINDOW_SECONDS: u64 = 300;
/// Largest message body `cortex.sign_msg` signs, in bytes.
pub const CORTEX_SIGN_MAX_PAYLOAD_BYTES: usize = 64 * 1024;
/// Longest chain id or nonce `cortex.sign_msg` signs, in bytes (V_T364_S1b_t2g N4).
pub const CORTEX_SIGN_MAX_FIELD_BYTES: usize = 256;

// ---- T-364 r4 (OQ-50 B): per-purpose body parsing and canonicalisation ----
//
// `cortex.sign_msg` signs only well-formed, canonical bodies: each purpose's
// body is parsed into the shape its verifier accepts and re-emitted exactly as
// that verifier re-marshals it in Go (`encoding/json`, struct field order, HTML
// escaping on), so the verifier's byte-compare accepts only this form.
// Verifiers: relay-ticket-request = KNIRVSERVER
// internal/cortex/connection/relay_ticket.go RelayTicketHandler.checkRequest
// (the Oracle re-verifies the same payload); record-write = backend_server
// internal/cortex/recordwrite.go RecordWriteVerifier; cortex-register =
// backend_server internal/cortex/register.go RegisterVerifier;
// supervision-owner-confirmation = CLI
// internal/supervisor/confirmcarry (payload `knirv.supervision.confirmation.v1`)
// and the K3 server route.

/// Go `encoding/json` string encoding as `json.Marshal` writes it (HTML escaping
/// on): the verifier re-marshals its struct with Go, so the signed bytes must be
/// byte-identical to Go's.
fn go_json_string(out: &mut String, value: &str) {
    out.push('"');
    for c in value.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '\u{08}' => out.push_str("\\b"),
            '\u{0c}' => out.push_str("\\f"),
            '<' => out.push_str("\\u003c"),
            '>' => out.push_str("\\u003e"),
            '&' => out.push_str("\\u0026"),
            '\u{2028}' => out.push_str("\\u2028"),
            '\u{2029}' => out.push_str("\\u2029"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
}

/// Appends `"name":value`, with a comma first when the object already has a field.
fn push_json_string(out: &mut String, name: &str, value: &str) {
    if !out.ends_with('{') {
        out.push(',');
    }
    out.push('"');
    out.push_str(name);
    out.push_str("\":");
    go_json_string(out, value);
}

fn push_json_u64(out: &mut String, name: &str, value: u64) {
    if !out.ends_with('{') {
        out.push(',');
    }
    out.push('"');
    out.push_str(name);
    out.push_str("\":");
    out.push_str(&value.to_string());
}

/// The body must be a JSON object with exactly `keys`: no missing, no extra field.
fn exact_body<'a>(
    body: &'a Value,
    what: &str,
    keys: &[&str],
) -> Result<&'a serde_json::Map<String, Value>> {
    let object = body
        .as_object()
        .ok_or_else(|| format!("{what}: the body must be a JSON object"))?;
    if object.len() != keys.len() || keys.iter().any(|key| !object.contains_key(*key)) {
        return Err(format!(
            "{what}: the body must have exactly the fields {keys:?}"
        ));
    }
    Ok(object)
}

fn body_string<'a>(
    object: &'a serde_json::Map<String, Value>,
    what: &str,
    key: &str,
) -> Result<&'a str> {
    object
        .get(key)
        .and_then(Value::as_str)
        .ok_or_else(|| format!("{what}: {key} must be a string"))
}

fn body_u64(object: &serde_json::Map<String, Value>, what: &str, key: &str) -> Result<u64> {
    object
        .get(key)
        .and_then(Value::as_u64)
        .ok_or_else(|| format!("{what}: {key} must be a non-negative integer"))
}

fn body_positive_i64(
    object: &serde_json::Map<String, Value>,
    what: &str,
    key: &str,
) -> Result<i64> {
    let value = object
        .get(key)
        .and_then(Value::as_i64)
        .ok_or_else(|| format!("{what}: {key} must be an integer"))?;
    if value <= 0 {
        return Err(format!("{what}: {key} must be positive"));
    }
    Ok(value)
}

fn lower_hex(bytes: &[u8]) -> String {
    bytes.iter().map(|b| format!("{b:02x}")).collect()
}

fn all_bytes_in(value: &str, allowed: &str) -> bool {
    let allowed = allowed.as_bytes();
    value.bytes().all(|b| allowed.contains(&b))
}

fn require_lower_hex(value: &str, what: &str, name: &str, min: usize, max: usize) -> Result<()> {
    if value.len() < min || value.len() > max || !all_bytes_in(value, "0123456789abcdef") {
        return Err(format!(
            "{what}: {name} must be {min}..{max} lowercase hex characters"
        ));
    }
    Ok(())
}

/// `^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`, the Cortex registry's ID pattern.
fn is_cortex_id(value: &str) -> bool {
    let bytes = value.as_bytes();
    !bytes.is_empty()
        && bytes.len() <= 128
        && bytes[0].is_ascii_alphanumeric()
        && all_bytes_in(
            value,
            "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-",
        )
}

/// The registry's register-nonce pattern: `^[A-Za-z0-9][A-Za-z0-9_.-]{7,127}$`.
fn is_register_nonce(value: &str) -> bool {
    let bytes = value.as_bytes();
    (8..=128).contains(&bytes.len())
        && bytes[0].is_ascii_alphanumeric()
        && all_bytes_in(
            value,
            "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-",
        )
}

/// Canonical `relay-ticket-request` body, bound to the envelope nonce
/// (`rt:<connection_id>:<16-64 hex>`) and window. The verifier checks the
/// Cortex, Connection, Stem and hold server-side; the core checks the shape.
fn canonical_relay_ticket_request(
    body: &Value,
    nonce: &str,
    issued: u64,
    expires: u64,
) -> Result<Vec<u8>> {
    const WHAT: &str = "cortex: relay-ticket-request body";
    let object = exact_body(
        body,
        WHAT,
        &[
            "connection_id",
            "stem_id",
            "holder_pubkey",
            "target_peer_id",
            "resource",
            "audience",
            "max_spend",
            "issued_at_unix",
            "expires_at_unix",
        ],
    )?;
    let connection_id = body_string(object, WHAT, "connection_id")?;
    if connection_id.is_empty() || connection_id.len() > 256 {
        return Err(format!("{WHAT}: connection_id must be 1..256 bytes"));
    }
    let stem_id = body_string(object, WHAT, "stem_id")?;
    if stem_id.is_empty() || stem_id.len() > 256 {
        return Err(format!("{WHAT}: stem_id must be 1..256 bytes"));
    }
    let holder = body_string(object, WHAT, "holder_pubkey")?;
    if holder.len() != 66
        || !(holder.starts_with("02") || holder.starts_with("03"))
        || !all_bytes_in(holder, "0123456789abcdef")
    {
        return Err(format!(
            "{WHAT}: holder_pubkey must be a compressed secp256k1 key in lowercase hex"
        ));
    }
    let target = body_string(object, WHAT, "target_peer_id")?;
    if target.is_empty()
        || target.len() > 128
        || !all_bytes_in(
            target,
            "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._:-",
        )
    {
        return Err(format!(
            "{WHAT}: target_peer_id must be 1..128 of [A-Za-z0-9._:-]"
        ));
    }
    if body_string(object, WHAT, "resource")? != "knirv://gateway/tunnel/relay"
        || body_string(object, WHAT, "audience")? != "gateway"
    {
        return Err(format!(
            "{WHAT}: resource and audience must be the relay scope"
        ));
    }
    let max_spend = body_string(object, WHAT, "max_spend")?;
    let amount = max_spend.parse::<u64>().map_err(|_| {
        format!("{WHAT}: max_spend must be a positive decimal of at most 20 digits")
    })?;
    if amount == 0
        || max_spend.len() > 20
        || max_spend.starts_with('0')
        || !all_bytes_in(max_spend, "0123456789")
    {
        return Err(format!(
            "{WHAT}: max_spend must be a positive decimal of at most 20 digits"
        ));
    }
    let body_issued = body_u64(object, WHAT, "issued_at_unix")?;
    let body_expires = body_u64(object, WHAT, "expires_at_unix")?;
    if body_issued != issued || body_expires != expires {
        return Err(format!(
            "{WHAT}: issued_at_unix/expires_at_unix differ from the signed window"
        ));
    }
    let prefix = format!("rt:{connection_id}:");
    let tail = nonce
        .strip_prefix(prefix.as_str())
        .ok_or_else(|| format!("{WHAT}: the nonce must be rt:<connection_id>:<16-64 hex>"))?;
    require_lower_hex(tail, WHAT, "nonce tail", 16, 64)?;
    let mut out = String::from("{");
    push_json_string(&mut out, "connection_id", connection_id);
    push_json_string(&mut out, "stem_id", stem_id);
    push_json_string(&mut out, "holder_pubkey", holder);
    push_json_string(&mut out, "target_peer_id", target);
    push_json_string(&mut out, "resource", "knirv://gateway/tunnel/relay");
    push_json_string(&mut out, "audience", "gateway");
    push_json_string(&mut out, "max_spend", max_spend);
    push_json_u64(&mut out, "issued_at_unix", body_issued);
    push_json_u64(&mut out, "expires_at_unix", body_expires);
    out.push('}');
    Ok(out.into_bytes())
}

/// Canonical `cortex-register` body: the registry's `RegisterBody`, signed by the
/// very key it registers (proof of possession: `cortex_id` and `public_key` must
/// be this session's), with the registry's envelope nonce and window binding.
fn canonical_cortex_register(
    body: &Value,
    public: &[u8],
    cortex: &str,
    nonce: &str,
    issued: u64,
    expires: u64,
) -> Result<Vec<u8>> {
    const WHAT: &str = "cortex: cortex-register body";
    let object = exact_body(
        body,
        WHAT,
        &[
            "schema",
            "cortex_id",
            "key_format",
            "public_key_alg",
            "public_key",
            "subject_digest",
            "register_nonce",
            "issued_at_unix",
            "expires_at_unix",
        ],
    )?;
    if body_string(object, WHAT, "schema")? != "knirv.cortex.register.v2" {
        return Err(format!("{WHAT}: schema must be knirv.cortex.register.v2"));
    }
    let id = body_string(object, WHAT, "cortex_id")?;
    if !is_cortex_id(id) {
        return Err(format!("{WHAT}: malformed cortex_id"));
    }
    if id != cortex {
        return Err(format!(
            "{WHAT}: cortex_id is not this session's Cortex (proof of possession)"
        ));
    }
    if body_string(object, WHAT, "key_format")? != "secp256k1"
        || body_string(object, WHAT, "public_key_alg")? != "secp256k1"
    {
        return Err(format!(
            "{WHAT}: key_format and public_key_alg must be secp256k1"
        ));
    }
    if body_string(object, WHAT, "public_key")? != lower_hex(public) {
        return Err(format!(
            "{WHAT}: public_key is not this session's key (proof of possession)"
        ));
    }
    require_lower_hex(
        body_string(object, WHAT, "subject_digest")?,
        WHAT,
        "subject_digest",
        64,
        64,
    )?;
    let register_nonce = body_string(object, WHAT, "register_nonce")?;
    if !is_register_nonce(register_nonce) {
        return Err(format!("{WHAT}: malformed register_nonce"));
    }
    let body_issued = body_u64(object, WHAT, "issued_at_unix")?;
    let body_expires = body_u64(object, WHAT, "expires_at_unix")?;
    if body_issued != issued || body_expires != expires {
        return Err(format!(
            "{WHAT}: the window differs from the signed envelope's"
        ));
    }
    if nonce != format!("register:{id}:{register_nonce}") {
        return Err(format!(
            "{WHAT}: the nonce must be register:<cortex_id>:<register_nonce>"
        ));
    }
    let mut out = String::from("{");
    push_json_string(&mut out, "schema", "knirv.cortex.register.v2");
    push_json_string(&mut out, "cortex_id", id);
    push_json_string(&mut out, "key_format", "secp256k1");
    push_json_string(&mut out, "public_key_alg", "secp256k1");
    push_json_string(&mut out, "public_key", &lower_hex(public));
    push_json_string(
        &mut out,
        "subject_digest",
        body_string(object, WHAT, "subject_digest")?,
    );
    push_json_string(&mut out, "register_nonce", register_nonce);
    push_json_u64(&mut out, "issued_at_unix", body_issued);
    push_json_u64(&mut out, "expires_at_unix", body_expires);
    out.push('}');
    Ok(out.into_bytes())
}

/// Canonical `record-write` body: the F2 `RecordBody`, owned by this session's
/// Cortex, with the envelope nonce equal to the record id.
fn canonical_record_write(body: &Value, cortex: &str, nonce: &str) -> Result<Vec<u8>> {
    const WHAT: &str = "cortex: record-write body";
    let object = exact_body(
        body,
        WHAT,
        &[
            "record_id",
            "owner_cortex_id",
            "type",
            "visibility",
            "schema_version",
            "content_hash",
            "creation_time_unix",
        ],
    )?;
    let record_id = body_string(object, WHAT, "record_id")?;
    if record_id.is_empty() {
        return Err(format!("{WHAT}: record_id is required"));
    }
    let owner = body_string(object, WHAT, "owner_cortex_id")?;
    if owner != cortex {
        return Err(format!(
            "{WHAT}: owner_cortex_id is not this session's Cortex"
        ));
    }
    let kind = body_string(object, WHAT, "type")?;
    if kind.is_empty() {
        return Err(format!("{WHAT}: type is required"));
    }
    let visibility = body_string(object, WHAT, "visibility")?;
    if visibility != "private" && visibility != "public" {
        return Err(format!("{WHAT}: visibility must be private or public"));
    }
    let schema_version = body_string(object, WHAT, "schema_version")?;
    if schema_version.is_empty() {
        return Err(format!("{WHAT}: schema_version is required"));
    }
    let content_hash = body_string(object, WHAT, "content_hash")?;
    if content_hash.is_empty() {
        return Err(format!("{WHAT}: content_hash is required"));
    }
    let creation = body_positive_i64(object, WHAT, "creation_time_unix")? as u64;
    if nonce != record_id {
        return Err(format!("{WHAT}: the nonce must equal record_id"));
    }
    let mut out = String::from("{");
    push_json_string(&mut out, "record_id", record_id);
    push_json_string(&mut out, "owner_cortex_id", owner);
    push_json_string(&mut out, "type", kind);
    push_json_string(&mut out, "visibility", visibility);
    push_json_string(&mut out, "schema_version", schema_version);
    push_json_string(&mut out, "content_hash", content_hash);
    push_json_u64(&mut out, "creation_time_unix", creation);
    out.push('}');
    Ok(out.into_bytes())
}

/// Canonical `supervision-owner-confirmation` body: the K3 confirmation payload
/// (`knirv.supervision.confirmation.v1`), owned by this session's Cortex, with
/// 1..512 items sorted by event digest and the payload nonce equal to the
/// envelope nonce. The items root is the verifier's check, not the core's.
fn canonical_supervision_confirmation(body: &Value, cortex: &str, nonce: &str) -> Result<Vec<u8>> {
    const WHAT: &str = "cortex: supervision-owner-confirmation body";
    let object = exact_body(
        body,
        WHAT,
        &[
            "schema",
            "cortex_id",
            "stem_id",
            "project_id",
            "proof_root",
            "session_id",
            "items",
            "items_root",
            "confirmed_at",
            "nonce",
        ],
    )?;
    if body_string(object, WHAT, "schema")? != "knirv.supervision.confirmation.v1" {
        return Err(format!(
            "{WHAT}: schema must be knirv.supervision.confirmation.v1"
        ));
    }
    let id = body_string(object, WHAT, "cortex_id")?;
    if id != cortex {
        return Err(format!("{WHAT}: cortex_id is not this session's Cortex"));
    }
    for name in ["stem_id", "project_id", "proof_root", "session_id"] {
        if body_string(object, WHAT, name)?.is_empty() {
            return Err(format!("{WHAT}: {name} is required"));
        }
    }
    let items = object
        .get("items")
        .and_then(Value::as_array)
        .ok_or_else(|| format!("{WHAT}: items must be an array"))?;
    if items.is_empty() || items.len() > 512 {
        return Err(format!("{WHAT}: items must list 1..512 episodes"));
    }
    let mut encoded_items = String::new();
    let mut previous: Option<String> = None;
    for item in items {
        let item = exact_body(item, WHAT, &["episode_id", "event_digest", "class"])?;
        let episode = body_string(item, WHAT, "episode_id")?;
        let digest = body_string(item, WHAT, "event_digest")?;
        let class = body_string(item, WHAT, "class")?;
        if episode.is_empty() || digest.is_empty() {
            return Err(format!(
                "{WHAT}: an item is missing episode_id or event_digest"
            ));
        }
        if class != "gold" && class != "contrast" {
            return Err(format!("{WHAT}: an item class must be gold or contrast"));
        }
        if let Some(previous) = &previous {
            if digest < previous.as_str() {
                return Err(format!("{WHAT}: items must be sorted by event_digest"));
            }
        }
        previous = Some(digest.to_owned());
        if !encoded_items.is_empty() {
            encoded_items.push(',');
        }
        encoded_items.push('{');
        push_json_string(&mut encoded_items, "episode_id", episode);
        push_json_string(&mut encoded_items, "event_digest", digest);
        push_json_string(&mut encoded_items, "class", class);
        encoded_items.push('}');
    }
    let items_root = body_string(object, WHAT, "items_root")?;
    if items_root.is_empty() {
        return Err(format!("{WHAT}: items_root is required"));
    }
    let confirmed_at = body_positive_i64(object, WHAT, "confirmed_at")? as u64;
    let body_nonce = body_string(object, WHAT, "nonce")?;
    if body_nonce.is_empty() || body_nonce != nonce {
        return Err(format!(
            "{WHAT}: the payload nonce must equal the envelope nonce"
        ));
    }
    let mut out = String::from("{");
    push_json_string(&mut out, "schema", "knirv.supervision.confirmation.v1");
    push_json_string(&mut out, "cortex_id", id);
    push_json_string(&mut out, "stem_id", body_string(object, WHAT, "stem_id")?);
    push_json_string(
        &mut out,
        "project_id",
        body_string(object, WHAT, "project_id")?,
    );
    push_json_string(
        &mut out,
        "proof_root",
        body_string(object, WHAT, "proof_root")?,
    );
    push_json_string(
        &mut out,
        "session_id",
        body_string(object, WHAT, "session_id")?,
    );
    out.push_str(",\"items\":[");
    out.push_str(&encoded_items);
    out.push(']');
    push_json_string(&mut out, "items_root", items_root);
    push_json_u64(&mut out, "confirmed_at", confirmed_at);
    push_json_string(&mut out, "nonce", body_nonce);
    out.push('}');
    Ok(out.into_bytes())
}

fn push_varint(out: &mut Vec<u8>, mut value: u64) {
    while value >= 0x80 {
        out.push(value as u8 | 0x80);
        value >>= 7;
    }
    out.push(value as u8);
}

fn proto_bytes(out: &mut Vec<u8>, field: u64, value: &[u8]) {
    push_varint(out, field << 3 | 2);
    push_varint(out, value.len() as u64);
    out.extend_from_slice(value);
}

fn proto_uint(out: &mut Vec<u8>, field: u64, value: u64) {
    push_varint(out, field << 3);
    push_varint(out, value);
}

fn read_varint(data: &[u8], offset: &mut usize) -> Result<u64> {
    let mut value = 0u64;
    let mut shift = 0u32;
    while shift < 64 {
        let byte = *data.get(*offset).ok_or("cortex: truncated proto field")?;
        *offset += 1;
        value |= u64::from(byte & 0x7f) << shift;
        if byte < 0x80 {
            return Ok(value);
        }
        shift += 7;
    }
    Err("cortex: proto varint overflow".into())
}

fn read_len_field<'a>(data: &'a [u8], offset: &mut usize) -> Result<&'a [u8]> {
    let length = usize::try_from(read_varint(data, offset)?).map_err(|_| "cortex: proto field too long")?;
    let start = *offset;
    let end = start.checked_add(length).ok_or("cortex: proto field too long")?;
    if end > data.len() {
        return Err("cortex: truncated proto field".into());
    }
    *offset = end;
    Ok(&data[start..end])
}

/// Skips a field with an unknown number (proto forward compatibility). Known
/// fields are matched by number and wire type first.
fn skip_field(data: &[u8], offset: &mut usize, wire: u64) -> Result<()> {
    match wire {
        0 => {
            read_varint(data, offset)?;
        }
        1 => {
            if data.len() - *offset < 8 {
                return Err("cortex: truncated proto field".into());
            }
            *offset += 8;
        }
        2 => {
            read_len_field(data, offset)?;
        }
        5 => {
            if data.len() - *offset < 4 {
                return Err("cortex: truncated proto field".into());
            }
            *offset += 4;
        }
        other => return Err(format!("cortex: unsupported proto wire type {other}")),
    }
    Ok(())
}

/// HKDF-SHA256 (RFC 5869) with a zero salt: the seed-derived wrap key K_seed.
/// 64-byte BIP-39 seed in, info "knirv.cortex.v1", 32 bytes out (N3). S3 owns
/// the golden vectors; this helper is the shape they pin.
fn cortex_seed_key(seed: &[u8]) -> Result<Zeroizing<[u8; 32]>> {
    let mut extract =
        <Hmac<Sha256> as Mac>::new_from_slice(&[0u8; 32]).map_err(|e| e.to_string())?;
    extract.update(seed);
    let prk = extract.finalize().into_bytes();
    let mut expand = <Hmac<Sha256> as Mac>::new_from_slice(&prk).map_err(|e| e.to_string())?;
    expand.update(CORTEX_SEED_INFO);
    expand.update(&[1u8]);
    let okm = expand.finalize().into_bytes();
    let mut out = Zeroizing::new([0u8; 32]);
    out.copy_from_slice(&okm[..32]);
    Ok(out)
}

/// `cortex-` + hex of the first 16 bytes of SHA-256(public key), the CLI's rule.
fn cortex_id(public_key: &[u8]) -> String {
    let digest = Sha256::digest(public_key);
    let hex: String = digest[..16].iter().map(|b| format!("{b:02x}")).collect();
    format!("cortex-{hex}")
}

fn encode_cortex_content(id: &str, private_key: &[u8], public_key: &[u8]) -> Zeroizing<Vec<u8>> {
    let mut keypair = Zeroizing::new(Vec::new());
    proto_bytes(&mut keypair, 1, CORTEX_KEY_FORMAT.as_bytes());
    proto_bytes(&mut keypair, 2, private_key);
    proto_bytes(&mut keypair, 3, public_key);
    let mut out = Zeroizing::new(Vec::new());
    proto_uint(&mut out, 1, CORTEX_SCHEMA_VERSION);
    proto_bytes(&mut out, 2, id.as_bytes());
    proto_bytes(&mut out, 3, &keypair[..]);
    out
}

/// The fields of `CortexFileContentProto` this unit reads (4 `vault`, 5-7 are
/// not used by the identity ops).
struct CortexContent {
    cortex_id: String,
    key_format: String,
    private_key: Zeroizing<Vec<u8>>,
    public_key: Vec<u8>,
}

fn decode_cortex_keypair(data: &[u8]) -> Result<(String, Zeroizing<Vec<u8>>, Vec<u8>)> {
    let (mut format, mut private, mut public) = (None, None, None);
    let mut offset = 0;
    while offset < data.len() {
        let tag = read_varint(data, &mut offset)?;
        match (tag >> 3, tag & 7) {
            (1, 2) => {
                let raw = read_len_field(data, &mut offset)?;
                format = Some(String::from_utf8(raw.to_vec()).map_err(|_| "cortex: key_format is not utf-8")?);
            }
            (2, 2) => private = Some(Zeroizing::new(read_len_field(data, &mut offset)?.to_vec())),
            (3, 2) => public = Some(read_len_field(data, &mut offset)?.to_vec()),
            (_, wire) => skip_field(data, &mut offset, wire)?,
        }
    }
    Ok((
        format.ok_or("cortex: identity keypair missing key_format")?,
        private.ok_or("cortex: identity keypair missing private_key")?,
        public.ok_or("cortex: identity keypair missing public_key")?,
    ))
}

fn decode_cortex_content(data: &[u8]) -> Result<CortexContent> {
    let (mut schema, mut id, mut keypair) = (None, None, None);
    let mut offset = 0;
    while offset < data.len() {
        let tag = read_varint(data, &mut offset)?;
        match (tag >> 3, tag & 7) {
            (1, 0) => schema = Some(read_varint(data, &mut offset)?),
            (2, 2) => {
                let raw = read_len_field(data, &mut offset)?;
                id = Some(String::from_utf8(raw.to_vec()).map_err(|_| "cortex: cortex_id is not utf-8")?);
            }
            (3, 2) => keypair = Some(decode_cortex_keypair(read_len_field(data, &mut offset)?)?),
            (_, wire) => skip_field(data, &mut offset, wire)?,
        }
    }
    if schema != Some(CORTEX_SCHEMA_VERSION) {
        return Err(format!("cortex: unsupported schema version {schema:?} (expected {CORTEX_SCHEMA_VERSION})"));
    }
    let (key_format, private_key, public_key) = keypair.ok_or("cortex: content missing identity_keypair")?;
    Ok(CortexContent {
        cortex_id: id.ok_or("cortex: content missing cortex_id")?,
        key_format,
        private_key,
        public_key,
    })
}

fn encode_cortex_envelope(content: &[u8], salt: &[u8]) -> Vec<u8> {
    let mut out = Vec::new();
    proto_bytes(&mut out, 1, content);
    proto_bytes(&mut out, 2, salt);
    out
}

/// Seals one `EncryptedCortexFile` layer: scrypt(password, salt) + AES-256-GCM
/// with the nonce at the front of `encrypted_content` (the keyfile format).
#[cfg(feature = "secrets")]
fn seal_cortex_envelope(payload: &[u8], password: &[u8], salt: &[u8], nonce: &[u8]) -> Result<Vec<u8>> {
    if password.is_empty() {
        return Err("cortex: passphrase is required".into());
    }
    if salt.len() != SALT_BYTES || nonce.len() != NONCE_BYTES {
        return Err("cortex: bad salt or nonce length".into());
    }
    let params = scrypt::Params::new(CORTEX_SCRYPT_LOG_N, CORTEX_SCRYPT_R, CORTEX_SCRYPT_P, KEY_BYTES)
        .map_err(|e| e.to_string())?;
    let mut key = Zeroizing::new([0u8; KEY_BYTES]);
    scrypt::scrypt(password, salt, &params, &mut key[..]).map_err(|e| e.to_string())?;
    let cipher = Aes256Gcm::new_from_slice(&key[..]).map_err(|e| e.to_string())?;
    let ciphertext = cipher
        .encrypt(Nonce::from_slice(nonce), payload)
        .map_err(|_| "cortex: envelope encryption failed".to_owned())?;
    let mut content = Vec::with_capacity(NONCE_BYTES + ciphertext.len());
    content.extend_from_slice(nonce);
    content.extend_from_slice(&ciphertext);
    Ok(encode_cortex_envelope(&content, salt))
}

#[cfg(not(feature = "secrets"))]
fn seal_cortex_envelope(_payload: &[u8], _password: &[u8], _salt: &[u8], _nonce: &[u8]) -> Result<Vec<u8>> {
    Err(CORTEX_ENVELOPE_HOLD.into())
}

/// Opens one `EncryptedCortexFile` layer (scrypt + AES-256-GCM).
#[cfg(feature = "secrets")]
fn open_cortex_envelope(serialized: &[u8], password: &[u8]) -> Result<Vec<u8>> {
    crate::secrets::decrypt_with(serialized, crate::secrets::Secret::Password(password)).map_err(|e| e.to_string())
}

#[cfg(not(feature = "secrets"))]
fn open_cortex_envelope(_serialized: &[u8], _password: &[u8]) -> Result<Vec<u8>> {
    Err(CORTEX_ENVELOPE_HOLD.into())
}

fn extract_mnemonic(payload: &[u8]) -> Result<Zeroizing<String>> {
    fn visit(value: &Value) -> Option<String> {
        match value {
            Value::Object(map) => {
                if let Some(Value::String(m)) = map.get("mnemonic") {
                    return Some(m.clone());
                }
                map.values().find_map(visit)
            }
            _ => None,
        }
    }
    let mut parsed: Value = serde_json::from_slice(payload).map_err(|_| "Vault payload is malformed")?;
    let found = visit(&parsed).map(Zeroizing::new).map(|m| normalise_mnemonic(&m));
    scrub(&mut parsed);
    match found {
        Some(m) if !m.is_empty() => Ok(m),
        _ => Err("Legacy vault does not contain a recoverable mnemonic".into()),
    }
}

/// `{"mnemonic":"..."}` built so that no un-wiped copy of the phrase is left behind
/// (a `json!` value would clone it into an ordinary `String`).
fn mnemonic_payload(mnemonic: &str) -> Zeroizing<Vec<u8>> {
    let escaped = Zeroizing::new(serde_json::to_string(mnemonic).expect("a string serializes"));
    let mut out = Zeroizing::new(Vec::with_capacity(escaped.len() + 14));
    out.extend_from_slice(b"{\"mnemonic\":");
    out.extend_from_slice(escaped.as_bytes());
    out.push(b'}');
    out
}

/// Overwrites every string inside a parsed value.
pub fn scrub(value: &mut Value) {
    match value {
        Value::String(s) => s.zeroize(),
        Value::Array(items) => items.iter_mut().for_each(scrub),
        Value::Object(map) => map.values_mut().for_each(scrub),
        _ => {}
    }
}

// ---- sessions and operations ------------------------------------------------

impl Vault {
    pub fn new() -> Self {
        Self::default()
    }

    /// Wipes every session.
    pub fn zeroize_all(&mut self) {
        self.sessions.clear(); // each Secret zeroizes on drop
    }

    pub fn session_count(&self) -> usize {
        self.sessions.len()
    }

    fn open_session(&mut self, id: &str, seed: Secret) -> Result<()> {
        if id.is_empty() {
            return Err("session_id is required".into());
        }
        if self.sessions.contains_key(id) {
            return Err("session_id is already in use".into());
        }
        self.sessions.insert(id.to_owned(), seed);
        Ok(())
    }

    fn seed(&self, id: &str) -> Result<&Secret> {
        self.sessions.get(id).ok_or_else(|| "Session not found or expired".to_owned())
    }

    fn account(&self, id: &str, index: u32) -> Result<Value> {
        let key = account_key(self.seed(id)?, index)?;
        let public = public_key(&key)?;
        Ok(json!({ "address": address_from_public_key(&public)?, "public_key": b64(&public) }))
    }

    /// Opens a session from a mnemonic and seals it into a v2 envelope.
    fn establish(&mut self, payload: &Value, mnemonic: Zeroizing<String>, with_phrase: bool) -> Result<Value> {
        let password = Zeroizing::new(field(payload, "password")?.to_owned());
        let session_id = field(payload, "session_id")?.to_owned();
        let salt = bytes_field(payload, "salt", SALT_BYTES)?;
        let nonce = bytes_field(payload, "nonce", NONCE_BYTES)?;
        let created_at = field(payload, "created_at")?;
        let seed = seed_from_mnemonic(&mnemonic)?;
        let envelope = seal(&mnemonic_payload(&mnemonic), &password, &salt, &nonce, created_at)?;
        self.open_session(&session_id, seed)?;
        let account = match self.account(&session_id, 0) {
            Ok(account) => account,
            Err(error) => {
                self.sessions.remove(&session_id);
                return Err(error);
            }
        };
        let mut out = json!({ "session_id": session_id, "account": account, "envelope": envelope });
        if with_phrase {
            out["recovery_phrase"] = Value::String(mnemonic.to_string());
        }
        Ok(out)
    }

    /// `cortex.create`: seals this session's account key into a two-wrap
    /// `.cortex`. The host supplies the two salts, the two nonces and the
    /// timestamp (R4a: this core has no RNG); the private key never leaves.
    fn cortex_create(&mut self, payload: &Value) -> Result<Value> {
        let session_id = field(payload, "session_id")?;
        let passphrase = Zeroizing::new(field(payload, "passphrase")?.to_owned());
        // The keyfile envelope has no timestamp field; created_at is carried
        // for the vault payload rewrite (C2) and validated here (R4a).
        let created_at = field(payload, "created_at")?;
        if created_at.trim().is_empty() {
            return Err("cortex: created_at is required".into());
        }
        let inner_salt = bytes_field(payload, "inner_salt", SALT_BYTES)?;
        let inner_nonce = bytes_field(payload, "inner_nonce", NONCE_BYTES)?;
        let outer_salt = bytes_field(payload, "outer_salt", SALT_BYTES)?;
        let outer_nonce = bytes_field(payload, "outer_nonce", NONCE_BYTES)?;
        if inner_salt == outer_salt || inner_nonce == outer_nonce {
            return Err("cortex: the two wraps must not reuse a salt or a nonce".into());
        }
        let key = account_key(self.seed(session_id)?, 0)?;
        let public = public_key(&*key)?;
        let id = cortex_id(&public);
        let content = encode_cortex_content(&id, &key[..], &public);
        let seed_key = cortex_seed_key(&self.seed(session_id)?[..])?;
        let inner = seal_cortex_envelope(&content[..], &seed_key[..], &inner_salt, &inner_nonce)?;
        let mut two_wrap = Vec::with_capacity(CORTEX_TWO_WRAP_MAGIC.len() + inner.len());
        two_wrap.extend_from_slice(CORTEX_TWO_WRAP_MAGIC);
        two_wrap.extend_from_slice(&inner);
        let outer = seal_cortex_envelope(&two_wrap, passphrase.as_bytes(), &outer_salt, &outer_nonce)?;
        Ok(json!({ "cortex_id": id, "cortex_outer": b64(&outer) }))
    }

    /// `cortex.open`: opens the two wraps and refuses any file whose stored key
    /// is not this session's account key (N5). Returns the Cortex ID and the
    /// public key only.
    fn cortex_open(&mut self, payload: &Value) -> Result<Value> {
        let session_id = field(payload, "session_id")?;
        let passphrase = Zeroizing::new(field(payload, "passphrase")?.to_owned());
        let outer = un_b64(field(payload, "cortex_outer")?, "cortex_outer")?;
        let two_wrap = Zeroizing::new(open_cortex_envelope(&outer, passphrase.as_bytes())?);
        let inner = two_wrap
            .strip_prefix(CORTEX_TWO_WRAP_MAGIC)
            .ok_or("cortex: not a two-wrap Cortex file: open it in the controller")?;
        let seed_key = cortex_seed_key(&self.seed(session_id)?[..])?;
        // N5: the inner wrap is keyed by THIS session's seed key, so a failure here
        // means the file was sealed for another Cortex session; keep the detail.
        let content = Zeroizing::new(open_cortex_envelope(inner, &seed_key[..]).map_err(|e| {
            format!("cortex: the stored Cortex key is not this session's account key ({e})")
        })?);
        let stored = decode_cortex_content(&content[..])?;
        if stored.key_format != CORTEX_KEY_FORMAT {
            return Err("cortex: unsupported Cortex key format".into());
        }
        let mut private = Zeroizing::new([0u8; 32]);
        if stored.private_key.len() != private.len() {
            return Err("cortex: stored Cortex private key has the wrong length".into());
        }
        private.copy_from_slice(&stored.private_key);
        // N5: internally consistent, and the same key this session derives.
        let derived = public_key(&*private)?;
        if derived != stored.public_key {
            return Err("cortex: stored public key does not match its private key".into());
        }
        if cortex_id(&stored.public_key) != stored.cortex_id {
            return Err("cortex: stored Cortex ID does not match its public key".into());
        }
        let account = account_key(self.seed(session_id)?, 0)?;
        if *private != *account {
            return Err("cortex: the stored Cortex key is not this session's account key".into());
        }
        let public = b64(&stored.public_key);
        Ok(json!({ "cortex_id": stored.cortex_id, "public_key": public }))
    }

    /// `cortex.sign_msg` (T-224 S1b): signs ONE Cortex-domain message with this
    /// session's account key 0 (`m/44'/118'/0'/0/0`, the Cortex key, OQ-18 B).
    ///
    /// The signing domain is fixed to `knirv.cortex`; the caller names only the
    /// purpose, which must be one of `CORTEX_SIGN_PURPOSES`. A `domain` field, when
    /// present, must be exactly `knirv.cortex` (any other domain is refused), and an
    /// `index` field, when present, must be 0. The reply is the signed envelope
    /// (`envelope`, `signature`, `public_key`, `address`) and nothing else: the key
    /// never leaves the vault. `session.sign_msg` keeps refusing the Cortex domain (S8),
    /// so this is the only way to sign one.
    fn cortex_sign_msg(&self, payload: &Value) -> Result<Value> {
        if let Some(domain) = payload.get("domain") {
            if domain.as_str() != Some(signing::CORTEX_DOMAIN) {
                return Err("cortex: only the knirv.cortex signing domain is signable here".into());
            }
        }
        if let Some(index) = payload.get("index") {
            if index.as_u64() != Some(0) {
                return Err("cortex: Cortex messages are signed only by account 0".into());
            }
        }
        let purpose = field(payload, "purpose")?;
        if !CORTEX_SIGN_PURPOSES.contains(&purpose) {
            return Err("cortex: this purpose is not signable (fixed list)".into());
        }
        let chain_id = field(payload, "chain_id")?;
        let nonce = field(payload, "nonce")?;
        if chain_id.trim().is_empty() || nonce.trim().is_empty() {
            return Err("cortex: chain_id and nonce are required".into());
        }
        if chain_id.len() > CORTEX_SIGN_MAX_FIELD_BYTES || nonce.len() > CORTEX_SIGN_MAX_FIELD_BYTES
        {
            return Err("cortex: chain_id and nonce are at most 256 bytes".into());
        }
        let issued = payload
            .get("issued_at_unix")
            .and_then(Value::as_u64)
            .ok_or("cortex: issued_at_unix is required")?;
        let expires = payload
            .get("expires_at_unix")
            .and_then(Value::as_u64)
            .ok_or("cortex: expires_at_unix is required")?;
        if issued == 0 || expires <= issued || expires - issued > CORTEX_SIGN_MAX_WINDOW_SECONDS {
            return Err("cortex: the message window must be 1 to 300 seconds".into());
        }
        let body = un_b64(field(payload, "payload")?, "payload")?;
        if body.is_empty() || body.len() > CORTEX_SIGN_MAX_PAYLOAD_BYTES {
            return Err("cortex: the message body must be 1 byte to 64 KiB".into());
        }
        let fields: Value = serde_json::from_slice(&body)
            .map_err(|e| format!("cortex: the body is not JSON: {e}"))?;
        let key = account_key(self.seed(field(payload, "session_id")?)?, 0)?;
        let public = public_key(&*key)?;
        let cortex = cortex_id(&public);
        let canonical = match purpose {
            "relay-ticket-request" => {
                canonical_relay_ticket_request(&fields, nonce, issued, expires)?
            }
            "cortex-register" => {
                canonical_cortex_register(&fields, &public, &cortex, nonce, issued, expires)?
            }
            "record-write" => canonical_record_write(&fields, &cortex, nonce)?,
            "supervision-owner-confirmation" => {
                canonical_supervision_confirmation(&fields, &cortex, nonce)?
            }
            _ => return Err("cortex: this purpose is not signable (fixed list)".into()),
        };
        let envelope = MessageEnvelope {
            schema_version: None,
            domain: signing::CORTEX_DOMAIN.to_owned(),
            purpose: purpose.to_owned(),
            chain_id: chain_id.to_owned(),
            nonce: nonce.to_owned(),
            issued_at_unix: issued,
            expires_at_unix: expires,
            payload: Some(canonical),
        };
        let signed = signing::sign_message_envelope(&key, &envelope).map_err(|e| e.to_string())?;
        serde_json::to_value(signed).map_err(|e| e.to_string())
    }

    /// Runs one operation. `payload` fields are documented in the ADR at the
    /// top of `crypto-core`; binary fields are base64.
    pub fn handle(&mut self, op: &str, payload: &Value) -> Result<Value> {
        match op {
            "vault.create" => {
                let entropy = un_b64(field(payload, "entropy")?, "entropy")?;
                let mnemonic = bip39::Mnemonic::from_entropy_in(bip39::Language::English, &entropy)
                    .map_err(|e| e.to_string())?;
                let phrase = Zeroizing::new(mnemonic.to_string());
                self.establish(payload, phrase, true)
            }
            "vault.import" => {
                let mnemonic = normalise_mnemonic(field(payload, "mnemonic")?);
                self.establish(payload, mnemonic, false)
            }
            "vault.unlock" => {
                let serialized = field(payload, "serialized")?;
                let password = Zeroizing::new(field(payload, "password")?.to_owned());
                let session_id = field(payload, "session_id")?.to_owned();
                let plaintext = open(serialized, &password)?;
                let mnemonic = extract_mnemonic(&plaintext)?;
                self.open_session(&session_id, seed_from_mnemonic(&mnemonic)?)?;
                match self.account(&session_id, 0) {
                    Ok(account) => Ok(json!({ "session_id": session_id, "account": account, "migrated": false })),
                    Err(error) => {
                        self.sessions.remove(&session_id);
                        Err(error)
                    }
                }
            }
            // The host decrypted a legacy vault (its format is retired and stays
            // in JavaScript) and hands over the mnemonic. The result is only
            // returned once the new envelope has been opened again successfully.
            "vault.migrate" => {
                let mnemonic = normalise_mnemonic(field(payload, "mnemonic")?);
                let password = Zeroizing::new(field(payload, "password")?.to_owned());
                let mut out = self.establish(payload, mnemonic.clone(), false)?;
                let session_id = field(payload, "session_id")?.to_owned();
                let envelope = out["envelope"].as_str().unwrap_or_default().to_owned();
                let verified = open(&envelope, &password)
                    .and_then(|plain| extract_mnemonic(&plain))
                    .map(|m| *m == *mnemonic);
                if !matches!(verified, Ok(true)) {
                    self.sessions.remove(&session_id);
                    return Err("Legacy vault migration verification failed".into());
                }
                out["migrated"] = Value::Bool(true);
                Ok(out)
            }
            "session.account" => {
                let index = payload.get("index").and_then(Value::as_u64).unwrap_or(0) as u32;
                self.account(field(payload, "session_id")?, index)
            }
            "session.sign_tx" => {
                let index = payload.get("index").and_then(Value::as_u64).unwrap_or(0) as u32;
                let request: DirectSignRequest = serde_json::from_value(payload.get("tx").cloned().unwrap_or_default())
                    .map_err(|e| format!("invalid transaction: {e}"))?;
                let key = account_key(self.seed(field(payload, "session_id")?)?, index)?;
                let signed = signing::sign_direct_transaction(&key, &request).map_err(|e| e.to_string())?;
                serde_json::to_value(signed).map_err(|e| e.to_string())
            }
            "session.sign_msg" => {
                let index = payload.get("index").and_then(Value::as_u64).unwrap_or(0) as u32;
                let envelope: MessageEnvelope =
                    serde_json::from_value(payload.get("envelope").cloned().unwrap_or_default())
                        .map_err(|e| format!("invalid envelope: {e}"))?;
                // S8: Cortex messages are signed only by the cortex.* operations
                // (the account key is the Cortex key, so this domain must not be
                // signable by any JS holding a session id).
                if envelope.domain == signing::CORTEX_DOMAIN {
                    return Err("cortex: knirv.cortex messages are signed through the cortex operations, not session.sign_msg".into());
                }
                let key = account_key(self.seed(field(payload, "session_id")?)?, index)?;
                let signed = signing::sign_message_envelope(&key, &envelope).map_err(|e| e.to_string())?;
                serde_json::to_value(signed).map_err(|e| e.to_string())
            }
            "session.close" => {
                self.sessions.remove(field(payload, "session_id")?);
                Ok(json!({ "closed": true }))
            }
            "address.from_pubkey" => {
                let public = un_b64(field(payload, "pubkey")?, "pubkey")?;
                Ok(json!({ "address": address_from_public_key(&public)? }))
            }
            "cortex.create" => self.cortex_create(payload),
            "cortex.open" => self.cortex_open(payload),
            "cortex.sign_msg" => self.cortex_sign_msg(payload),
            other => Err(format!("Unknown vault request: {other}")),
        }
    }
}

/// Known-answer check for `self_test`: cheap (no Argon2), exercises BIP-39,
/// SLIP-10, the address encoding and AES-GCM.
pub fn self_test() -> bool {
    let mnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about";
    let Ok(seed) = seed_from_mnemonic(mnemonic) else { return false };
    let Ok(key) = account_key(&seed, 0) else { return false };
    let Ok(public) = public_key(&key) else { return false };
    let Ok(address) = address_from_public_key(&public) else { return false };
    let Ok(cipher) = Aes256Gcm::new_from_slice(&[7u8; 32]) else { return false };
    let nonce = Nonce::from_slice(&[1u8; NONCE_BYTES]);
    let round = cipher
        .encrypt(nonce, b"knirv".as_ref())
        .and_then(|ct| cipher.decrypt(nonce, ct.as_ref()));
    let mut wiped = [1u8; 4];
    wiped.zeroize();
    address == SELF_TEST_ADDRESS && round.as_deref() == Ok(b"knirv".as_ref()) && wiped == [0; 4]
}

/// Address of account 0 for the "abandon … about" mnemonic (from the golden vectors).
const SELF_TEST_ADDRESS: &str = "knirv19rl4cm2hmr8afy4kldpxz3fka4jguq0amauk25";

#[cfg(test)]
mod cortex_tests {
    use super::*;

    const MNEMONIC: &str = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about";
    const OTHER_MNEMONIC: &str = "legal winner thank year wave sausage worth useful legal winner thank yellow";
    const PASS: &str = "cortex-test-passphrase";
    // BIP-39 seed of MNEMONIC (empty passphrase) and
    // K_seed = HKDF-SHA256(seed, zero salt, info "knirv.cortex.v1", 32).
    const SEED_HEX: &str = "5eb00bbddcf069084889a8ab9155568165f5c453ccb85e70811aaed6f6da5fc19a5ac40b389cd370d086206dec8aa6c43daea6690f20ad3d8d48b2d2ce9e38e4";
    const K_SEED_HEX: &str = "451cd19149a3abfe86af92407ef95de67abe431d7385dcceeac008a85fc3c4b1";

    fn unhex(s: &str) -> Vec<u8> {
        (0..s.len()).step_by(2).map(|i| u8::from_str_radix(&s[i..i + 2], 16).unwrap()).collect()
    }

    fn session(vault: &mut Vault, id: &str, mnemonic: &str) {
        vault
            .handle(
                "vault.import",
                &json!({
                    "mnemonic": mnemonic, "password": PASS, "session_id": id,
                    "salt": b64(&[0u8; SALT_BYTES]), "nonce": b64(&[0u8; NONCE_BYTES]), "created_at": "t"
                }),
            )
            .unwrap();
    }

    #[cfg(feature = "secrets")]
    fn randomness(inner_salt: u8, inner_nonce: u8, outer_salt: u8, outer_nonce: u8) -> Value {
        json!({
            "inner_salt": b64(&[inner_salt; SALT_BYTES]),
            "inner_nonce": b64(&[inner_nonce; NONCE_BYTES]),
            "outer_salt": b64(&[outer_salt; SALT_BYTES]),
            "outer_nonce": b64(&[outer_nonce; NONCE_BYTES]),
            "created_at": "2026-12-11T00:00:00Z",
        })
    }

    #[cfg(feature = "secrets")]
    fn create(vault: &mut Vault, fields: &Value) -> Result<Value> {
        let mut request = fields.clone();
        request["session_id"] = json!("s");
        request["passphrase"] = json!(PASS);
        vault.handle("cortex.create", &request)
    }

    #[cfg(feature = "secrets")]
    fn try_open(vault: &mut Vault, session_id: &str, passphrase: &str, cortex_outer: &str) -> Result<Value> {
        vault.handle(
            "cortex.open",
            &json!({ "session_id": session_id, "passphrase": passphrase, "cortex_outer": cortex_outer }),
        )
    }

    /// Re-wraps arbitrary content as a two-wrap file under session "s" of
    /// `vault`, so the open-side refusals can be exercised with crafted files.
    #[cfg(feature = "secrets")]
    fn wrap_for(vault: &Vault, content: &[u8]) -> String {
        let seed: &[u8] = vault.seed("s").unwrap();
        let seed_key = cortex_seed_key(seed).unwrap();
        let inner = seal_cortex_envelope(content, &seed_key[..], &[1u8; SALT_BYTES], &[2u8; NONCE_BYTES]).unwrap();
        let mut two_wrap = CORTEX_TWO_WRAP_MAGIC.to_vec();
        two_wrap.extend_from_slice(&inner);
        let outer = seal_cortex_envelope(&two_wrap, PASS.as_bytes(), &[3u8; SALT_BYTES], &[4u8; NONCE_BYTES]).unwrap();
        b64(&outer)
    }

    #[test]
    fn cortex_seed_key_matches_the_pinned_vector() {
        let key = cortex_seed_key(&unhex(SEED_HEX)).unwrap();
        let hex: String = key.iter().map(|b| format!("{b:02x}")).collect();
        assert_eq!(hex, K_SEED_HEX);
    }

    #[test]
    fn cortex_content_proto_round_trips() {
        let private = [7u8; 32];
        let public = public_key(&private).unwrap();
        let id = cortex_id(&public);
        let encoded = encode_cortex_content(&id, &private, &public);
        let decoded = decode_cortex_content(&encoded[..]).unwrap();
        assert_eq!(decoded.cortex_id, id);
        assert_eq!(decoded.key_format, CORTEX_KEY_FORMAT);
        assert_eq!(decoded.private_key[..], private[..]);
        assert_eq!(decoded.public_key, public);
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_create_returns_the_id_and_outer_wrap_only() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let out = create(&mut vault, &randomness(1, 2, 3, 4)).unwrap();
        let keys: Vec<String> = out.as_object().unwrap().keys().cloned().collect();
        assert_eq!(keys.join(","), "cortex_id,cortex_outer");
        let account = vault.handle("session.account", &json!({"session_id": "s"})).unwrap();
        let public = un_b64(account["public_key"].as_str().unwrap(), "pk").unwrap();
        assert_eq!(out["cortex_id"], json!(cortex_id(&public)));
        let id = out["cortex_id"].as_str().unwrap();
        assert!(id.starts_with("cortex-"));
        assert_eq!(id.len(), "cortex-".len() + 32);
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_create_uses_the_host_random_values() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let out = create(&mut vault, &randomness(1, 2, 3, 4)).unwrap();
        let outer = un_b64(out["cortex_outer"].as_str().unwrap(), "outer").unwrap();
        let (outer_content, outer_salt) = crate::secrets::parse_envelope(&outer).unwrap();
        assert_eq!(outer_salt, [3u8; SALT_BYTES]);
        assert_eq!(outer_content[..NONCE_BYTES], [4u8; NONCE_BYTES]);
        let two_wrap = crate::secrets::decrypt(&outer, PASS.as_bytes()).unwrap();
        let inner = two_wrap.strip_prefix(CORTEX_TWO_WRAP_MAGIC).unwrap();
        let (inner_content, inner_salt) = crate::secrets::parse_envelope(inner).unwrap();
        assert_eq!(inner_salt, [1u8; SALT_BYTES]);
        assert_eq!(inner_content[..NONCE_BYTES], [2u8; NONCE_BYTES]);
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_create_refuses_reused_randomness() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let mut fields = randomness(1, 2, 3, 4);
        fields["outer_salt"] = fields["inner_salt"].clone();
        let err = create(&mut vault, &fields).unwrap_err();
        assert!(err.contains("must not reuse"), "{err}");
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_create_requires_the_passphrase() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let mut request = randomness(1, 2, 3, 4);
        request["session_id"] = json!("s");
        request["passphrase"] = json!("");
        assert!(vault.handle("cortex.create", &request).is_err());
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_open_round_trips_and_returns_no_key() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let created = create(&mut vault, &randomness(1, 2, 3, 4)).unwrap();
        let opened = try_open(&mut vault, "s", PASS, created["cortex_outer"].as_str().unwrap()).unwrap();
        let keys: Vec<String> = opened.as_object().unwrap().keys().cloned().collect();
        assert_eq!(keys.join(","), "cortex_id,public_key");
        assert_eq!(opened["cortex_id"], created["cortex_id"]);
        let account = vault.handle("session.account", &json!({"session_id": "s"})).unwrap();
        assert_eq!(opened["public_key"], account["public_key"]);
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_open_refuses_the_wrong_passphrase() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let created = create(&mut vault, &randomness(1, 2, 3, 4)).unwrap();
        let err = try_open(&mut vault, "s", "wrong", created["cortex_outer"].as_str().unwrap()).unwrap_err();
        let lowered = err.to_lowercase();
        assert!(lowered.contains("password") || lowered.contains("corrupt"), "{err}");
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_open_refuses_a_key_that_is_not_the_account_key() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let created = create(&mut vault, &randomness(1, 2, 3, 4)).unwrap();
        session(&mut vault, "other", OTHER_MNEMONIC);
        let err = try_open(&mut vault, "other", PASS, created["cortex_outer"].as_str().unwrap()).unwrap_err();
        assert!(err.contains("not this session's account key"), "{err}");
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_open_refuses_a_consistent_key_of_another_account() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        session(&mut vault, "other", OTHER_MNEMONIC);
        // Internally consistent (public matches private, ID matches public) but the
        // key of another account, wrapped under this session's seed key. Only the
        // final N5 check can refuse it, so this test kills mutant m2.
        let private = account_key(vault.seed("other").unwrap(), 0).unwrap();
        let public = public_key(&*private).unwrap();
        let content = encode_cortex_content(&cortex_id(&public), &private[..], &public);
        let wrapped = wrap_for(&vault, &content);
        let err = try_open(&mut vault, "s", PASS, &wrapped).unwrap_err();
        assert!(err.contains("not this session's account key"), "{err}");
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_open_refuses_a_mismatched_public_key() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let private = account_key(vault.seed("s").unwrap(), 0).unwrap();
        let other = public_key(&[9u8; 32]).unwrap();
        let content = encode_cortex_content(&cortex_id(&other), &private[..], &other);
        let wrapped = wrap_for(&vault, &content);
        let err = try_open(&mut vault, "s", PASS, &wrapped).unwrap_err();
        assert!(err.contains("does not match its private key"), "{err}");
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_open_refuses_a_mismatched_cortex_id() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let private = account_key(vault.seed("s").unwrap(), 0).unwrap();
        let public = public_key(&*private).unwrap();
        let content = encode_cortex_content("cortex-00000000000000000000000000000000", &private[..], &public);
        let wrapped = wrap_for(&vault, &content);
        let err = try_open(&mut vault, "s", PASS, &wrapped).unwrap_err();
        assert!(err.contains("Cortex ID does not match"), "{err}");
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_open_refuses_an_unknown_schema_version() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let private = account_key(vault.seed("s").unwrap(), 0).unwrap();
        let public = public_key(&*private).unwrap();
        let mut content = encode_cortex_content(&cortex_id(&public), &private[..], &public).to_vec();
        content[1] = 2; // field 1 (schema_version) is the first varint: 0x08 0x01
        let wrapped = wrap_for(&vault, &content);
        let err = try_open(&mut vault, "s", PASS, &wrapped).unwrap_err();
        assert!(err.contains("unsupported schema version"), "{err}");
    }

    #[cfg(feature = "secrets")]
    #[test]
    fn cortex_open_refuses_a_one_wrap_file() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let private = account_key(vault.seed("s").unwrap(), 0).unwrap();
        let public = public_key(&*private).unwrap();
        let content = encode_cortex_content(&cortex_id(&public), &private[..], &public);
        let one_wrap = b64(&seal_cortex_envelope(&content[..], PASS.as_bytes(), &[5u8; SALT_BYTES], &[6u8; NONCE_BYTES]).unwrap());
        let err = try_open(&mut vault, "s", PASS, &one_wrap).unwrap_err();
        assert!(err.contains("not a two-wrap"), "{err}");
    }

    #[test]
    fn sign_msg_refuses_the_cortex_domain() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let envelope = json!({
            "domain": "knirv.cortex", "purpose": "register", "chain_id": "knirv-test-1",
            "nonce": "n-1", "issued_at_unix": 1, "expires_at_unix": 2
        });
        let err = vault.handle("session.sign_msg", &json!({"session_id": "s", "envelope": envelope})).unwrap_err();
        assert!(err.contains("cortex operations"), "{err}");
    }

    #[test]
    fn sign_msg_still_signs_other_domains() {
        let mut vault = Vault::new();
        session(&mut vault, "s", MNEMONIC);
        let envelope = json!({
            "domain": "knirv.oracle", "purpose": "oracle-mint", "chain_id": "knirv-test-1",
            "nonce": "n-1", "issued_at_unix": 1, "expires_at_unix": 2
        });
        let signed = vault.handle("session.sign_msg", &json!({"session_id": "s", "envelope": envelope})).unwrap();
        assert!(!signed["signature"].as_str().unwrap().is_empty());
    }
}

#[cfg(test)]
mod cortex_sign_tests {
    use super::*;

    const MNEMONIC: &str = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about";
    const PASS: &str = "cortex-sign-test-password";
    /// Account 0 public key of MNEMONIC: the key the golden signatures verify under.
    const ACCOUNT0_PUBLIC_KEY_B64: &str = "Ak9OKtmcNNYLm6YoPJQxqEGK+GcyEpYfl6d7Y3f80Fti";
    const CHAIN: &str = "knirv-test-1";
    const ISSUED: u64 = 1800000000;
    const EXPIRES: u64 = 1800000120;
    /// This session's Cortex: `cortex-` + 32 hex of sha256(account 0 public key).
    const CORTEX: &str = "cortex-4916960e9ed5440a85fd688c1f5856f4";
    /// Account 0 public key of MNEMONIC, compressed hex (same key as the b64 above).
    const ACCOUNT0_PUBLIC_KEY_HEX: &str =
        "024f4e2ad99c34d60b9ba6283c9431a8418af8673212961f97a77b6377fcd05b62";
    const CONFIRM_NONCE: &str = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1";
    /// (purpose, marshalled envelope, signature): computed OUTSIDE this crate (Python:
    /// BIP-32 over hashlib, hand-written protobuf-style envelope, RFC 6979 ECDSA, low-S).
    /// Each case signs the per-purpose canonical body of `body_for` with `nonce_for`.
    const GOLDEN: [(&str, &str, &str); 4] = [
        ("relay-ticket-request", "ChBrbmlydi5tZXNzYWdlLnYxEgxrbmlydi5jb3J0ZXgaFHJlbGF5LXRpY2tldC1yZXF1ZXN0Igxrbmlydi10ZXN0LTEqHnJ0OmNvbm4tczFiLTE6MDEyMzQ1Njc4OWFiY2RlZjCApKfaBjj4pKfaBkK3AnsiY29ubmVjdGlvbl9pZCI6ImNvbm4tczFiLTEiLCJzdGVtX2lkIjoic3RlbS1zMWItMSIsImhvbGRlcl9wdWJrZXkiOiIwMjRmNGUyYWQ5OWMzNGQ2MGI5YmE2MjgzYzk0MzFhODQxOGFmODY3MzIxMjk2MWY5N2E3N2I2Mzc3ZmNkMDViNjIiLCJ0YXJnZXRfcGVlcl9pZCI6IjEyRDNLb29XUzFiUGVlciIsInJlc291cmNlIjoia25pcnY6Ly9nYXRld2F5L3R1bm5lbC9yZWxheSIsImF1ZGllbmNlIjoiZ2F0ZXdheSIsIm1heF9zcGVuZCI6IjEwMCIsImlzc3VlZF9hdF91bml4IjoxODAwMDAwMDAwLCJleHBpcmVzX2F0X3VuaXgiOjE4MDAwMDAxMjB9", "KaLvgFAz2YliWxnNtVSM8VSNzovpipr+IFVGYj3zJf5giwlubuT+KAgn3plBjvz6AuFWb5Z4cV0JuwYacDZZ/w=="),
        ("cortex-register", "ChBrbmlydi5tZXNzYWdlLnYxEgxrbmlydi5jb3J0ZXgaD2NvcnRleC1yZWdpc3RlciIMa25pcnYtdGVzdC0xKkJyZWdpc3Rlcjpjb3J0ZXgtNDkxNjk2MGU5ZWQ1NDQwYTg1ZmQ2ODhjMWY1ODU2ZjQ6czFiLXJlZ2lzdGVyLTAwMDEwgKSn2gY4+KSn2gZClQN7InNjaGVtYSI6ImtuaXJ2LmNvcnRleC5yZWdpc3Rlci52MiIsImNvcnRleF9pZCI6ImNvcnRleC00OTE2OTYwZTllZDU0NDBhODVmZDY4OGMxZjU4NTZmNCIsImtleV9mb3JtYXQiOiJzZWNwMjU2azEiLCJwdWJsaWNfa2V5X2FsZyI6InNlY3AyNTZrMSIsInB1YmxpY19rZXkiOiIwMjRmNGUyYWQ5OWMzNGQ2MGI5YmE2MjgzYzk0MzFhODQxOGFmODY3MzIxMjk2MWY5N2E3N2I2Mzc3ZmNkMDViNjIiLCJzdWJqZWN0X2RpZ2VzdCI6ImEwMzNmYzAyYjZhMDRjODI1ZTU5OGYzNzA2MDBjNDMzM2JhNDYwYzg0ZjUxNDJlYTg5M2Y2MzRjNDQyNmE2NjgiLCJyZWdpc3Rlcl9ub25jZSI6InMxYi1yZWdpc3Rlci0wMDAxIiwiaXNzdWVkX2F0X3VuaXgiOjE4MDAwMDAwMDAsImV4cGlyZXNfYXRfdW5peCI6MTgwMDAwMDEyMH0=", "NmAuSCJH5pD6Lh0Nyu6osiTZkeiWMs7YgryefFH9Go1ZASaYVpQKNSwGSeniUNLi3Z/xYZ62jAmSbP/opLIz0A=="),
        ("record-write", "ChBrbmlydi5tZXNzYWdlLnYxEgxrbmlydi5jb3J0ZXgaDHJlY29yZC13cml0ZSIMa25pcnYtdGVzdC0xKgxyZWMtczFiLTAwMDEwgKSn2gY4+KSn2gZChQJ7InJlY29yZF9pZCI6InJlYy1zMWItMDAwMSIsIm93bmVyX2NvcnRleF9pZCI6ImNvcnRleC00OTE2OTYwZTllZDU0NDBhODVmZDY4OGMxZjU4NTZmNCIsInR5cGUiOiJub3RlIiwidmlzaWJpbGl0eSI6InByaXZhdGUiLCJzY2hlbWFfdmVyc2lvbiI6InYxIiwiY29udGVudF9oYXNoIjoiNTczMzk3YzVlOTY4YTBmODM4YTcyYjhhNjM2NjJhNzhhOWViNThmZDg2OGZmNjNlYTJmMGE4YTUzOGRmMzBkZSIsImNyZWF0aW9uX3RpbWVfdW5peCI6MTgwMDAwMDAwMH0=", "bukSWvOy5ujpf7xkqn/Xyq/NPQwQIE8aAe9tS+ibwo0aqD7koR16qMDZUJJ5VF/tipqQRkOTMRTOIyDu86cBtQ=="),
        ("supervision-owner-confirmation", "ChBrbmlydi5tZXNzYWdlLnYxEgxrbmlydi5jb3J0ZXgaHnN1cGVydmlzaW9uLW93bmVyLWNvbmZpcm1hdGlvbiIMa25pcnYtdGVzdC0xKkBhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExMICkp9oGOPikp9oGQrUEeyJzY2hlbWEiOiJrbmlydi5zdXBlcnZpc2lvbi5jb25maXJtYXRpb24udjEiLCJjb3J0ZXhfaWQiOiJjb3J0ZXgtNDkxNjk2MGU5ZWQ1NDQwYTg1ZmQ2ODhjMWY1ODU2ZjQiLCJzdGVtX2lkIjoic3RlbS1zMWItMSIsInByb2plY3RfaWQiOiJwcm9qLXMxYi0xIiwicHJvb2Zfcm9vdCI6IjhiZDRmYzZiZWY1NmI1NDI0YmY0ZDc3YTJkNTVhNmVjMDU5MTg5YmJkODFlODViZmMxODZiZWE2YmJmMjRlZGIiLCJzZXNzaW9uX2lkIjoic2Vzcy1zMWItMSIsIml0ZW1zIjpbeyJlcGlzb2RlX2lkIjoiZXAtMSIsImV2ZW50X2RpZ2VzdCI6ImI2NWMzODFmZmY2M2Q5MzAxYWZmNmJlMmQ3MjVlYjUxMjUwZTJlZGUyZTYyZDNhYjI2NjI2MmQ0N2YzNDhmYTgiLCJjbGFzcyI6ImdvbGQifV0sIml0ZW1zX3Jvb3QiOiJiNjVjMzgxZmZmNjNkOTMwMWFmZjZiZTJkNzI1ZWI1MTI1MGUyZWRlMmU2MmQzYWIyNjYyNjJkNDdmMzQ4ZmE4IiwiY29uZmlybWVkX2F0IjoxODAwMDAwMDAxLCJub25jZSI6ImExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTFhMWExYTEifQ==", "wkfLmGbOwm4ZnoHeB4UF3xF83Jl7w/CLeV1bf/luSXQ1wUXpZc+1ISZg7WybKm8r6SAgNHUuOsztmfXWsZTFrw=="),
    ];

    fn vault_with_session(id: &str) -> Vault {
        let mut vault = Vault::new();
        vault
            .handle(
                "vault.import",
                &json!({
                    "mnemonic": MNEMONIC, "password": PASS, "session_id": id,
                    "salt": b64(&[0u8; SALT_BYTES]), "nonce": b64(&[0u8; NONCE_BYTES]), "created_at": "t"
                }),
            )
            .unwrap();
        vault
    }

    /// The canonical body of each purpose, keys in the verifier's struct order.
    fn body_for(purpose: &str) -> Value {
        match purpose {
            "relay-ticket-request" => json!({
                "connection_id": "conn-s1b-1",
                "stem_id": "stem-s1b-1",
                "holder_pubkey": ACCOUNT0_PUBLIC_KEY_HEX,
                "target_peer_id": "12D3KooWS1bPeer",
                "resource": "knirv://gateway/tunnel/relay",
                "audience": "gateway",
                "max_spend": "100",
                "issued_at_unix": ISSUED,
                "expires_at_unix": EXPIRES,
            }),
            "cortex-register" => json!({
                "schema": "knirv.cortex.register.v2",
                "cortex_id": CORTEX,
                "key_format": "secp256k1",
                "public_key_alg": "secp256k1",
                "public_key": ACCOUNT0_PUBLIC_KEY_HEX,
                "subject_digest": "a033fc02b6a04c825e598f370600c4333ba460c84f5142ea893f634c4426a668",
                "register_nonce": "s1b-register-0001",
                "issued_at_unix": ISSUED,
                "expires_at_unix": EXPIRES,
            }),
            "record-write" => json!({
                "record_id": "rec-s1b-0001",
                "owner_cortex_id": CORTEX,
                "type": "note",
                "visibility": "private",
                "schema_version": "v1",
                "content_hash": "573397c5e968a0f838a72b8a63662a78a9eb58fd868ff63ea2f0a8a538df30de",
                "creation_time_unix": ISSUED,
            }),
            "supervision-owner-confirmation" => json!({
                "schema": "knirv.supervision.confirmation.v1",
                "cortex_id": CORTEX,
                "stem_id": "stem-s1b-1",
                "project_id": "proj-s1b-1",
                "proof_root": "8bd4fc6bef56b5424bf4d77a2d55a6ec059189bbd81e85bfc186bea6bbf24edb",
                "session_id": "sess-s1b-1",
                "items": [{
                    "episode_id": "ep-1",
                    "event_digest": "b65c381fff63d9301aff6be2d725eb51250e2ede2e62d3ab266262d47f348fa8",
                    "class": "gold",
                }],
                "items_root": "b65c381fff63d9301aff6be2d725eb51250e2ede2e62d3ab266262d47f348fa8",
                "confirmed_at": ISSUED + 1,
                "nonce": CONFIRM_NONCE,
            }),
            _ => json!({}),
        }
    }

    fn nonce_for(purpose: &str) -> String {
        match purpose {
            "relay-ticket-request" => "rt:conn-s1b-1:0123456789abcdef".to_owned(),
            "cortex-register" => format!("register:{CORTEX}:s1b-register-0001"),
            "record-write" => "rec-s1b-0001".to_owned(),
            "supervision-owner-confirmation" => CONFIRM_NONCE.to_owned(),
            _ => "s1b-nonce".to_owned(),
        }
    }

    /// The canonical payload bytes: the body with keys in struct order, so serde_json's
    /// compact output is the byte form the verifiers compare.
    fn payload_for(purpose: &str) -> Vec<u8> {
        serde_json::to_vec(&body_for(purpose)).unwrap()
    }

    fn record_write_body_with_type_len(len: usize) -> Value {
        let mut body = body_for("record-write");
        body["type"] = json!("x".repeat(len));
        body
    }

    fn request_with_body(purpose: &str, body: Value) -> Value {
        let mut fields = request(purpose);
        fields["payload"] = json!(b64(&serde_json::to_vec(&body).unwrap()));
        fields
    }

    fn request(purpose: &str) -> Value {
        json!({
            "session_id": "s", "purpose": purpose, "chain_id": CHAIN, "nonce": nonce_for(purpose),
            "issued_at_unix": ISSUED, "expires_at_unix": EXPIRES, "payload": b64(&payload_for(purpose)),
        })
    }

    fn sign(vault: &mut Vault, fields: &Value) -> Result<Value> {
        vault.handle("cortex.sign_msg", fields)
    }

    #[test]
    fn cortex_sign_golden_vectors_per_purpose() {
        let mut vault = vault_with_session("s");
        for (purpose, envelope, signature) in GOLDEN {
            let reply = sign(&mut vault, &request(purpose)).unwrap();
            assert_eq!(reply["envelope"], envelope, "envelope for {purpose}");
            assert_eq!(reply["signature"], signature, "signature for {purpose}");
            assert_eq!(
                reply["public_key"], ACCOUNT0_PUBLIC_KEY_B64,
                "signer for {purpose}"
            );
            assert_eq!(reply["address"], SELF_TEST_ADDRESS, "address for {purpose}");
        }
    }

    #[test]
    fn cortex_sign_refuses_every_other_purpose() {
        let mut vault = vault_with_session("s");
        for purpose in [
            "cortex-revoke",
            "record-bundle",
            "stem-grant",
            "register",
            "relay-request",
            "resource-ticket",
            "Relay-Ticket-Request",
            "relay-ticket-request ",
            " record-write",
            "supervision-owner-confirmation ",
            "supervision-confirm",
            "Supervision-Confirm",
            "supervision_confirm",
            "supervision",
            "",
            "relay-ticket-request\n",
        ] {
            assert!(
                sign(&mut vault, &request(purpose)).is_err(),
                "purpose {purpose:?} was signed"
            );
        }
        let mut missing = request("record-write");
        missing.as_object_mut().unwrap().remove("purpose");
        assert!(
            sign(&mut vault, &missing).is_err(),
            "a request without a purpose was signed"
        );
    }

    #[test]
    fn cortex_sign_refuses_every_other_domain() {
        let mut vault = vault_with_session("s");
        for domain in [
            "knirv.chain",
            "knirv.controller",
            "knirv.oracle",
            "knirv.cortex.v2",
            "KNIRV.CORTEX",
            "",
            "relay-ticket-request",
        ] {
            let mut fields = request("record-write");
            fields["domain"] = json!(domain);
            assert!(
                sign(&mut vault, &fields).is_err(),
                "domain {domain:?} was accepted"
            );
        }
        let mut ok = request("record-write");
        ok["domain"] = json!("knirv.cortex");
        assert!(
            sign(&mut vault, &ok).is_ok(),
            "the Cortex domain itself must be accepted"
        );
        let mut not_a_string = request("record-write");
        not_a_string["domain"] = json!(7);
        assert!(
            sign(&mut vault, &not_a_string).is_err(),
            "a non-string domain was accepted"
        );
    }

    #[test]
    fn cortex_sign_signature_does_not_verify_under_another_purpose() {
        let mut vault = vault_with_session("s");
        let reply = sign(&mut vault, &request("relay-ticket-request")).unwrap();
        let signed: signing::SignedMessageEnvelope = serde_json::from_value(reply).unwrap();
        let now = ISSUED + 1;
        signing::verify_message_payload(
            &signed,
            signing::CORTEX_DOMAIN,
            "relay-ticket-request",
            CHAIN,
            &payload_for("relay-ticket-request"),
            now,
        )
        .unwrap();
        for other in [
            "cortex-register",
            "record-write",
            "supervision-owner-confirmation",
        ] {
            assert!(
                signing::verify_message_payload(
                    &signed,
                    signing::CORTEX_DOMAIN,
                    other,
                    CHAIN,
                    &payload_for(other),
                    now
                )
                .is_err(),
                "a relay-ticket-request signature verified as {other}"
            );
        }
        // Nor under another signing domain, another chain, or another body.
        assert!(signing::verify_message_payload(
            &signed,
            "knirv.chain",
            "relay-ticket-request",
            CHAIN,
            &payload_for("relay-ticket-request"),
            now
        )
        .is_err());
        assert!(signing::verify_message_payload(
            &signed,
            signing::CORTEX_DOMAIN,
            "relay-ticket-request",
            "other",
            &payload_for("relay-ticket-request"),
            now
        )
        .is_err());
        assert!(signing::verify_message_payload(
            &signed,
            signing::CORTEX_DOMAIN,
            "relay-ticket-request",
            CHAIN,
            b"x",
            now
        )
        .is_err());
    }

    /// SUP 20:11: `supervision-owner-confirmation` is a fixed purpose of its own. Its signature
    /// verifies under exactly that purpose (and the Cortex domain, chain and body it was
    /// made for), under none of the other three purposes, and under no other signing domain;
    /// and the other purposes' signatures do not verify as `supervision-owner-confirmation`.
    #[test]
    fn cortex_sign_supervision_owner_confirmation_is_domain_separated() {
        let mut vault = vault_with_session("s");
        let reply = sign(&mut vault, &request("supervision-owner-confirmation")).unwrap();
        let signed: signing::SignedMessageEnvelope = serde_json::from_value(reply).unwrap();
        let now = ISSUED + 1;
        signing::verify_message_payload(
            &signed,
            signing::CORTEX_DOMAIN,
            "supervision-owner-confirmation",
            CHAIN,
            &payload_for("supervision-owner-confirmation"),
            now,
        )
        .unwrap();
        for other in ["relay-ticket-request", "cortex-register", "record-write"] {
            assert!(
                signing::verify_message_payload(
                    &signed,
                    signing::CORTEX_DOMAIN,
                    other,
                    CHAIN,
                    &payload_for(other),
                    now
                )
                .is_err(),
                "a supervision-owner-confirmation signature verified as {other}"
            );
        }
        for domain in ["knirv.chain", "knirv.controller", "knirv.oracle"] {
            assert!(
                signing::verify_message_payload(
                    &signed,
                    domain,
                    "supervision-owner-confirmation",
                    CHAIN,
                    &payload_for("supervision-owner-confirmation"),
                    now
                )
                .is_err(),
                "a supervision-owner-confirmation signature verified under {domain}"
            );
        }
        for purpose in ["relay-ticket-request", "cortex-register", "record-write"] {
            let other = sign(&mut vault, &request(purpose)).unwrap();
            let other: signing::SignedMessageEnvelope = serde_json::from_value(other).unwrap();
            assert!(
                signing::verify_message_payload(
                    &other,
                    signing::CORTEX_DOMAIN,
                    "supervision-owner-confirmation",
                    CHAIN,
                    &payload_for("supervision-owner-confirmation"),
                    now
                )
                .is_err(),
                "a {purpose} signature verified as supervision-owner-confirmation"
            );
        }
        // The domain field cannot be used to sign it under another domain.
        let mut fields = request("supervision-owner-confirmation");
        fields["domain"] = json!("knirv.chain");
        assert!(sign(&mut vault, &fields).is_err());
    }

    #[test]
    fn cortex_sign_uses_account_zero_only() {
        let mut vault = vault_with_session("s");
        for index in [1u64, 2, 7, u64::from(u32::MAX)] {
            let mut fields = request("record-write");
            fields["index"] = json!(index);
            assert!(
                sign(&mut vault, &fields).is_err(),
                "index {index} was signed"
            );
        }
        let mut zero = request("record-write");
        zero["index"] = json!(0);
        assert!(sign(&mut vault, &zero).is_ok());
        let mut not_a_number = request("record-write");
        not_a_number["index"] = json!("0");
        assert!(
            sign(&mut vault, &not_a_number).is_err(),
            "a non-numeric index was accepted"
        );
    }

    #[test]
    fn cortex_sign_enforces_window_fields_and_body() {
        let mut vault = vault_with_session("s");
        let mut with = |name: &str, value: Value| {
            let mut fields = request("record-write");
            fields[name] = value;
            sign(&mut vault, &fields)
        };
        assert!(
            with(
                "expires_at_unix",
                json!(ISSUED + CORTEX_SIGN_MAX_WINDOW_SECONDS)
            )
            .is_ok(),
            "a 300 s window is the longest allowed"
        );
        assert!(
            with(
                "expires_at_unix",
                json!(ISSUED + CORTEX_SIGN_MAX_WINDOW_SECONDS + 1)
            )
            .is_err(),
            "a 301 s window was signed"
        );
        assert!(
            with("expires_at_unix", json!(ISSUED)).is_err(),
            "an empty window was signed"
        );
        assert!(
            with("expires_at_unix", json!(ISSUED - 1)).is_err(),
            "a negative window was signed"
        );
        assert!(
            with("issued_at_unix", json!(0)).is_err(),
            "issued_at 0 was signed"
        );
        assert!(
            with("issued_at_unix", json!("1800000000")).is_err(),
            "a string time was signed"
        );
        assert!(
            with("chain_id", json!("")).is_err(),
            "an empty chain id was signed"
        );
        assert!(
            with("chain_id", json!("  ")).is_err(),
            "a blank chain id was signed"
        );
        assert!(
            with("chain_id", json!("c".repeat(CORTEX_SIGN_MAX_FIELD_BYTES))).is_ok(),
            "a 256 byte chain id is the longest allowed"
        );
        assert!(
            with(
                "chain_id",
                json!("c".repeat(CORTEX_SIGN_MAX_FIELD_BYTES + 1))
            )
            .is_err(),
            "a chain id over 256 bytes was signed"
        );
        assert!(
            with("nonce", json!("")).is_err(),
            "an empty nonce was signed"
        );
        assert!(
            with("nonce", json!("n".repeat(CORTEX_SIGN_MAX_FIELD_BYTES + 1))).is_err(),
            "a nonce over 256 bytes was signed"
        );
        assert!(
            with("payload", json!("")).is_err(),
            "an empty body was signed"
        );
        assert!(
            with("payload", json!("not base64!")).is_err(),
            "a non-base64 body was signed"
        );
        let base = serde_json::to_vec(&body_for("record-write")).unwrap().len();
        let exact = serde_json::to_vec(&record_write_body_with_type_len(
            CORTEX_SIGN_MAX_PAYLOAD_BYTES - base + "note".len(),
        ))
        .unwrap();
        assert_eq!(exact.len(), CORTEX_SIGN_MAX_PAYLOAD_BYTES);
        assert!(
            with("payload", json!(b64(&exact))).is_ok(),
            "a 64 KiB body is the largest allowed"
        );
        let over = serde_json::to_vec(&record_write_body_with_type_len(
            CORTEX_SIGN_MAX_PAYLOAD_BYTES - base + "note".len() + 1,
        ))
        .unwrap();
        assert!(
            with("payload", json!(b64(&over))).is_err(),
            "a body over 64 KiB was signed"
        );
        assert!(
            with("session_id", json!("nobody")).is_err(),
            "an unknown session signed"
        );
    }

    #[test]
    fn cortex_sign_reply_holds_no_key_material() {
        let mut vault = vault_with_session("s");
        let reply = sign(&mut vault, &request("record-write")).unwrap();
        let mut names: Vec<&str> = reply
            .as_object()
            .unwrap()
            .keys()
            .map(String::as_str)
            .collect();
        names.sort_unstable();
        assert_eq!(names, ["address", "envelope", "public_key", "signature"]);
        let key = account_key(vault.seed("s").unwrap(), 0).unwrap();
        let hex: String = key.iter().map(|b| format!("{b:02x}")).collect();
        let text = reply.to_string();
        assert!(
            !text.contains(&hex),
            "the account private key (hex) is in the reply"
        );
        assert!(
            !text.contains(&b64(&key[..])),
            "the account private key (base64) is in the reply"
        );
        assert!(
            !text.contains(&b64(vault.seed("s").unwrap())),
            "the seed is in the reply"
        );
    }

    #[test]
    fn cortex_sign_has_no_key_export_path() {
        // The sign function's own source: the key is read once, by account_key, and is passed
        // only to sign_message_envelope; nothing renders it into a reply.
        let source = include_str!("vault.rs");
        let start = source
            .find("fn cortex_sign_msg")
            .expect("cortex_sign_msg is in vault.rs");
        let end = start
            + source[start..]
                .find("/// Runs one operation.")
                .expect("the dispatcher follows it");
        let body = &source[start..end];
        assert_eq!(
            body.matches("&key").count(),
            1,
            "the key is used in more than one place"
        );
        assert!(body.contains("sign_message_envelope(&key, &envelope)"));
        for banned in ["b64(&key", "hex", "to_vec()", "json!"] {
            assert!(
                !body.contains(banned),
                "{banned} appears in cortex_sign_msg"
            );
        }
        // No operation of the vault exports a key by name.
        let production = source.split("#[cfg(test)]").next().unwrap();
        for banned in [
            "cortex.export",
            "session.export",
            "account.export",
            "export_key",
            "get_private",
        ] {
            assert!(
                !production.contains(&format!("\"{banned}\"")),
                "an operation named {banned} exists"
            );
        }
    }

    #[test]
    fn session_sign_msg_still_refuses_the_cortex_domain() {
        let mut vault = vault_with_session("s");
        let envelope = |domain: &str| {
            json!({
                "domain": domain, "purpose": "record-write", "chain_id": CHAIN, "nonce": "rec-s1b-0001",
                "issued_at_unix": ISSUED, "expires_at_unix": EXPIRES, "payload": [1, 2, 3],
            })
        };
        let refused = vault.handle(
            "session.sign_msg",
            &json!({"session_id": "s", "envelope": envelope("knirv.cortex")}),
        );
        assert!(
            refused.is_err(),
            "session.sign_msg signed a knirv.cortex message (S8 regression)"
        );
        let other = vault.handle(
            "session.sign_msg",
            &json!({"session_id": "s", "envelope": envelope("knirv.chain")}),
        );
        assert!(
            other.is_ok(),
            "session.sign_msg stopped signing other domains"
        );
    }

    #[test]
    fn cortex_sign_refuses_malformed_bodies() {
        let mut vault = vault_with_session("s");
        for purpose in [
            "relay-ticket-request",
            "cortex-register",
            "record-write",
            "supervision-owner-confirmation",
        ] {
            for body in [json!([]), json!("x"), json!(7), json!(null)] {
                let shown = body.clone();
                assert!(
                    sign(&mut vault, &request_with_body(purpose, body)).is_err(),
                    "{purpose}: {shown} was signed"
                );
            }
            let mut missing = body_for(purpose);
            let first = missing.as_object().unwrap().keys().next().unwrap().clone();
            missing.as_object_mut().unwrap().remove(&first);
            assert!(
                sign(&mut vault, &request_with_body(purpose, missing)).is_err(),
                "{purpose}: a body without {first} was signed"
            );
            let mut wrong = body_for(purpose);
            wrong[first.as_str()] = json!([]);
            assert!(
                sign(&mut vault, &request_with_body(purpose, wrong)).is_err(),
                "{purpose}: {first} as an array was signed"
            );
        }
    }

    #[test]
    fn cortex_sign_refuses_extra_body_keys() {
        let mut vault = vault_with_session("s");
        for purpose in [
            "relay-ticket-request",
            "cortex-register",
            "record-write",
            "supervision-owner-confirmation",
        ] {
            let mut body = body_for(purpose);
            body["extra"] = json!("x");
            assert!(
                sign(&mut vault, &request_with_body(purpose, body)).is_err(),
                "{purpose}: an extra body key was signed"
            );
        }
        let mut body = body_for("supervision-owner-confirmation");
        body["items"].as_array_mut().unwrap()[0]["extra"] = json!("x");
        assert!(sign(
            &mut vault,
            &request_with_body("supervision-owner-confirmation", body)
        )
        .is_err());
    }

    #[test]
    fn cortex_sign_refuses_wrong_owner_cortex_id() {
        let mut vault = vault_with_session("s");
        let other = "cortex-00000000000000000000000000000000";
        let mut record = body_for("record-write");
        record["owner_cortex_id"] = json!(other);
        assert!(
            sign(&mut vault, &request_with_body("record-write", record)).is_err(),
            "a record-write owned by another Cortex was signed"
        );
        let mut confirmation = body_for("supervision-owner-confirmation");
        confirmation["cortex_id"] = json!(other);
        assert!(sign(
            &mut vault,
            &request_with_body("supervision-owner-confirmation", confirmation)
        )
        .is_err());
        let mut register = body_for("cortex-register");
        register["cortex_id"] = json!(other);
        assert!(sign(&mut vault, &request_with_body("cortex-register", register)).is_err());
        // The nonce is bound to the body id, so this one isolates the Cortex check.
        let mut register = body_for("cortex-register");
        register["cortex_id"] = json!(other);
        let mut fields = request_with_body("cortex-register", register);
        fields["nonce"] = json!(format!("register:{other}:s1b-register-0001"));
        assert!(
            sign(&mut vault, &fields).is_err(),
            "a registration for another Cortex was signed"
        );
        let mut register = body_for("cortex-register");
        register["public_key"] = json!(format!("02{}", "11".repeat(32)));
        assert!(
            sign(&mut vault, &request_with_body("cortex-register", register)).is_err(),
            "a registration carrying another key was signed (proof of possession)"
        );
    }

    #[test]
    fn cortex_sign_relay_body_binds_nonce_and_scope() {
        let mut vault = vault_with_session("s");
        let mut fields = request("relay-ticket-request");
        fields["nonce"] = json!("s1b-nonce");
        assert!(
            sign(&mut vault, &fields).is_err(),
            "a nonce not rt:<connection_id>:<hex> was signed"
        );
        for (name, value) in [
            ("resource", json!("knirv://gateway/tunnel/other")),
            ("audience", json!("other")),
            ("max_spend", json!("0")),
            ("max_spend", json!("007")),
            ("max_spend", json!("+7")),
            ("max_spend", json!("18446744073709551616")),
            ("holder_pubkey", json!("04ff")),
            ("target_peer_id", json!("not a peer!")),
        ] {
            let mut body = body_for("relay-ticket-request");
            body[name] = value.clone();
            assert!(
                sign(&mut vault, &request_with_body("relay-ticket-request", body)).is_err(),
                "relay body with {name} = {value} was signed"
            );
        }
        let mut body = body_for("relay-ticket-request");
        body["expires_at_unix"] = json!(EXPIRES - 1);
        assert!(
            sign(&mut vault, &request_with_body("relay-ticket-request", body)).is_err(),
            "a body window different from the envelope's was signed"
        );
        let mut record = request("record-write");
        record["nonce"] = json!("another-nonce");
        assert!(
            sign(&mut vault, &record).is_err(),
            "a record-write nonce not equal to record_id was signed"
        );
    }

    #[test]
    fn cortex_sign_register_body_matches_session() {
        let mut vault = vault_with_session("s");
        for (name, value) in [
            ("schema", json!("knirv.cortex.register.v1")),
            ("key_format", json!("ML-DSA")),
            ("public_key_alg", json!("ml-dsa-65")),
            ("subject_digest", json!("xyz")),
            ("register_nonce", json!("short")),
        ] {
            let mut body = body_for("cortex-register");
            body[name] = value.clone();
            assert!(
                sign(&mut vault, &request_with_body("cortex-register", body)).is_err(),
                "register body with {name} = {value} was signed"
            );
        }
        let mut fields = request("cortex-register");
        fields["nonce"] = json!(format!("register:{CORTEX}:other-nonce-0001"));
        assert!(
            sign(&mut vault, &fields).is_err(),
            "a register nonce not bound to the body was signed"
        );
    }

    #[test]
    fn cortex_sign_supervision_items_are_canonical() {
        let mut vault = vault_with_session("s");
        let mut empty = body_for("supervision-owner-confirmation");
        empty["items"] = json!([]);
        assert!(sign(
            &mut vault,
            &request_with_body("supervision-owner-confirmation", empty)
        )
        .is_err());
        let mut unsorted = body_for("supervision-owner-confirmation");
        unsorted["items"] = json!([
            {"episode_id": "b", "event_digest": "ff", "class": "gold"},
            {"episode_id": "a", "event_digest": "00", "class": "gold"}
        ]);
        assert!(
            sign(
                &mut vault,
                &request_with_body("supervision-owner-confirmation", unsorted)
            )
            .is_err(),
            "unsorted items were signed"
        );
        let mut bad_class = body_for("supervision-owner-confirmation");
        bad_class["items"].as_array_mut().unwrap()[0]["class"] = json!("silver");
        assert!(sign(
            &mut vault,
            &request_with_body("supervision-owner-confirmation", bad_class)
        )
        .is_err());
    }

    #[test]
    fn cortex_sign_canonicalises_body_key_order() {
        let mut vault = vault_with_session("s");
        let canonical = body_for("record-write");
        let mut shuffled = serde_json::Map::new();
        for (key, value) in canonical.as_object().unwrap().iter().rev() {
            shuffled.insert(key.clone(), value.clone());
        }
        let reply = sign(
            &mut vault,
            &request_with_body("record-write", Value::Object(shuffled)),
        )
        .unwrap();
        let signed: signing::SignedMessageEnvelope = serde_json::from_value(reply).unwrap();
        signing::verify_message_payload(
            &signed,
            signing::CORTEX_DOMAIN,
            "record-write",
            CHAIN,
            &payload_for("record-write"),
            ISSUED + 1,
        )
        .unwrap();
    }
}
