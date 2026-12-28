//! Relay end-to-end frame encryption (T-669 P1, OQ-1284 option B, owner rule 2026-12-28:
//! the Rust core is the source of truth, Go and TS mirror it through the bindings).
//!
//! Scheme (docs: DESIGN.md + DESIGN_ADDENDUM_rust_core.md; vectors: testvectors/relaye2e/relay_e2e_v1.json):
//! - shared secret: X25519 (RFC 7748, clamped by curve25519-dalek) per pairing;
//! - keys: HKDF-SHA256 (RFC 5869, empty salt) per direction, info = "knirv-relay-e2e-v1|pairing_id|direction";
//! - AEAD: AES-256-GCM, nonce = 4 zero bytes || seq (u64 BE),
//!   AAD = pairing_id 0x00 capability 0x00 seq (u64 BE). No plaintext digest: the AEAD tag covers the ciphertext;
//!   the envelope signature covers the ciphertext digest (P3).
//! - peer key pinning: `pin_peer_key` (never pins without a valid signature; first valid key pins;
//!   a different key for a pinned pairing is refused).
//!
//! No RNG and no I/O: safe for the wasm build. The relay never holds a private key or a direction key.

use crate::error::{Error, Result};
use aes_gcm::{
    aead::{Aead, KeyInit, Payload},
    Aes256Gcm, Key, Nonce,
};
use curve25519_dalek::constants::X25519_BASEPOINT;
use curve25519_dalek::montgomery::MontgomeryPoint;
use hmac::{Hmac, Mac};
use sha2::Sha256;
use std::collections::BTreeMap;

const INFO_PREFIX: &str = "knirv-relay-e2e-v1";
const DIRECTION_CLI_TO_CTRL: &str = "cli->ctrl";
const DIRECTION_CTRL_TO_CLI: &str = "ctrl->cli";

type HmacSha256 = Hmac<Sha256>;

/// The two AES-256 keys of one pairing.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DirectionKeys {
    pub cli_to_ctrl: [u8; 32],
    pub ctrl_to_cli: [u8; 32],
}

/// What a frame is authenticated against besides its ciphertext.
#[derive(Clone, Copy, Debug)]
pub struct FrameBinding<'a> {
    pub pairing_id: &'a str,
    pub capability: &'a str,
    pub seq: u64,
}

fn hmac(key: &[u8], parts: &[&[u8]]) -> Result<[u8; 32]> {
    let mut mac = <HmacSha256 as Mac>::new_from_slice(key).map_err(|e| Error::Crypto(format!("hmac key: {e}")))?;
    for p in parts {
        mac.update(p);
    }
    let out = mac.finalize().into_bytes();
    let mut b = [0u8; 32];
    b.copy_from_slice(&out);
    Ok(b)
}

/// RFC 5869 HKDF-SHA256 for a 32-byte output. Empty salt = 32 zero bytes (HMAC pads an empty key the same way).
fn hkdf_sha256_32(ikm: &[u8], info: &[u8]) -> Result<[u8; 32]> {
    let prk = hmac(&[0u8; 32], &[ikm])?;
    let counter = [0x01u8];
    hmac(&prk, &[info, &counter[..]])
}

/// X25519 public key for a 32-byte private key (RFC 7748 scalar mult of the base point, clamped).
/// No RNG here: the host supplies the 32 private bytes from its own CSPRNG (keeps the wasm build RNG-free).
pub fn public_key(private: &[u8; 32]) -> [u8; 32] {
    X25519_BASEPOINT.mul_clamped(*private).0
}

/// X25519 shared secret of my private key and the peer's public key. Rejects an all-zero result
/// (low-order peer point), per RFC 7748 section 6.1.
pub fn shared_secret(my_private: &[u8; 32], peer_public: &[u8; 32]) -> Result<[u8; 32]> {
    let shared = MontgomeryPoint(*peer_public).mul_clamped(*my_private).0;
    if shared.iter().all(|b| *b == 0) {
        return Err(Error::Crypto("relay e2e: low-order peer key".into()));
    }
    Ok(shared)
}

/// Per-direction keys for one pairing from the shared secret.
pub fn derive_direction_keys(secret: &[u8; 32], pairing_id: &str) -> Result<DirectionKeys> {
    if pairing_id.is_empty() {
        return Err(Error::Crypto("relay e2e: pairing id is required".into()));
    }
    let info = |dir: &str| format!("{INFO_PREFIX}|{pairing_id}|{dir}").into_bytes();
    Ok(DirectionKeys {
        cli_to_ctrl: hkdf_sha256_32(secret, &info(DIRECTION_CLI_TO_CTRL))?,
        ctrl_to_cli: hkdf_sha256_32(secret, &info(DIRECTION_CTRL_TO_CLI))?,
    })
}

fn nonce_for(seq: u64) -> [u8; 12] {
    let mut n = [0u8; 12];
    n[4..].copy_from_slice(&seq.to_be_bytes());
    n
}

fn aad_for(b: &FrameBinding<'_>) -> Vec<u8> {
    let mut aad = Vec::with_capacity(b.pairing_id.len() + b.capability.len() + 10);
    aad.extend_from_slice(b.pairing_id.as_bytes());
    aad.push(0);
    aad.extend_from_slice(b.capability.as_bytes());
    aad.push(0);
    aad.extend_from_slice(&b.seq.to_be_bytes());
    aad
}

fn cipher(key: &[u8; 32]) -> Aes256Gcm {
    Aes256Gcm::new(Key::<Aes256Gcm>::from_slice(key))
}

/// Seal one frame: returns ciphertext || 16-byte tag. Never reuse a (key, seq) pair.
pub fn seal_frame(key: &[u8; 32], b: &FrameBinding<'_>, plaintext: &[u8]) -> Result<Vec<u8>> {
    let aad = aad_for(b);
    cipher(key)
        .encrypt(Nonce::from_slice(&nonce_for(b.seq)), Payload { msg: plaintext, aad: &aad })
        .map_err(|_| Error::Crypto("relay e2e: seal failed".into()))
}

/// Open one frame. Any tamper, wrong key, seq, pairing or capability fails with one message.
pub fn open_frame(key: &[u8; 32], b: &FrameBinding<'_>, ciphertext: &[u8]) -> Result<Vec<u8>> {
    let aad = aad_for(b);
    cipher(key)
        .decrypt(Nonce::from_slice(&nonce_for(b.seq)), Payload { msg: ciphertext, aad: &aad })
        .map_err(|_| Error::Crypto("relay e2e: open failed".into()))
}

/// Pin the peer's e2e public key per pairing. `pins` is owned by the caller. `signature_valid` is the
/// caller's existing envelope check (`None` = absent). Refusals leave `pins` unchanged.
pub fn pin_peer_key(
    pins: &mut BTreeMap<String, [u8; 32]>,
    pairing_id: &str,
    incoming: &[u8; 32],
    signature_valid: Option<bool>,
) -> Result<()> {
    if pairing_id.is_empty() {
        return Err(Error::Crypto("relay e2e: pairing id is required".into()));
    }
    if signature_valid != Some(true) {
        return Err(Error::Crypto("relay e2e: peer key refused: signature invalid or absent".into()));
    }
    match pins.get(pairing_id) {
        None => {
            pins.insert(pairing_id.to_string(), *incoming);
            Ok(())
        }
        Some(pinned) if pinned == incoming => Ok(()),
        Some(_) => Err(Error::Crypto("relay e2e: peer key refused: different key for pinned pairing".into())),
    }
}
