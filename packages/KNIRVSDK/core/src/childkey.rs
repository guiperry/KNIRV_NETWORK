//! Cortex child-key derivation (artificial-identity pivot F1, step 2).
//!
//! A Cortex master key derives one grant-scoped child key per owner grant. The
//! derivation is HKDF-SHA256 (RFC 5869) over the master secret, with the grant
//! binding (owner, grant id, record scope, cap, expiry) in `info`, so a change to
//! any bound field yields an unrelated child key.
//!
//! The verifier (backend `internal/cortex/child_grant.go`) never re-derives the
//! child: it accepts a compressed secp256k1 33-byte public key and its address
//! `signing::address(pub, "knirv")`. Only `secp256k1` children are produced:
//! ML-DSA children are refused by that verifier, so they are refused here too.
//!
//! HKDF is implemented in-crate on the `hmac` and `sha2` dependencies (no `hkdf`
//! crate). Every bad input fails closed: no defaults, no scalar reduction, no retry.

use crate::error::{Error, Result};
use crate::signing;
use hmac::{Hmac, Mac};
use k256::SecretKey;
use sha2::Sha256;

/// HKDF salt for the child-key derivation (domain separation, versioned).
pub const CHILD_KEY_SALT: &[u8] = b"knirv.cortex.child_key.v1";
/// The only child algorithm the grant verifier accepts.
pub const CHILD_ALG_SECP256K1: &str = "secp256k1";

const HASH_LEN: usize = 32;

fn hmac_sha256(key: &[u8], parts: &[&[u8]]) -> Result<[u8; HASH_LEN]> {
    let mut mac =
        <Hmac<Sha256> as Mac>::new_from_slice(key).map_err(|e| Error::Crypto(e.to_string()))?;
    for part in parts {
        mac.update(part);
    }
    Ok(mac.finalize().into_bytes().into())
}

/// RFC 5869 HKDF-Extract with SHA-256. An empty salt is HashLen zero bytes.
pub fn hkdf_sha256_extract(salt: &[u8], ikm: &[u8]) -> Result<[u8; HASH_LEN]> {
    let zero = [0u8; HASH_LEN];
    let salt = if salt.is_empty() { &zero[..] } else { salt };
    hmac_sha256(salt, &[ikm])
}

/// RFC 5869 HKDF-Expand with SHA-256. `prk` must be at least HashLen bytes and
/// `len` must be in `1..=255*HashLen`.
pub fn hkdf_sha256_expand(prk: &[u8], info: &[u8], len: usize) -> Result<Vec<u8>> {
    if prk.len() < HASH_LEN {
        return Err(Error::Validation(format!(
            "hkdf prk must be at least {HASH_LEN} bytes"
        )));
    }
    if len == 0 || len > 255 * HASH_LEN {
        return Err(Error::Validation(format!(
            "hkdf output length {len} out of range"
        )));
    }
    let mut okm = Vec::with_capacity(len);
    let mut block: Vec<u8> = Vec::new();
    let mut counter: u8 = 1;
    while okm.len() < len {
        let t = hmac_sha256(prk, &[&block, info, &[counter]])?;
        block = t.to_vec();
        let take = (len - okm.len()).min(HASH_LEN);
        okm.extend_from_slice(&t[..take]);
        counter = counter.wrapping_add(1);
    }
    Ok(okm)
}

/// The grant fields a child key is bound to. They are the same values the owner
/// signs into `ChildGrant` (owner_cortex_id, grant_id, record_scope, cap_nrn,
/// expires_at_unix).
#[derive(Debug, Clone, Copy)]
pub struct ChildBinding<'a> {
    pub owner_cortex_id: &'a str,
    pub grant_id: &'a str,
    pub record_scope: &'a str,
    pub cap_nrn: u64,
    pub expires_at_unix: i64,
}

/// A derived child key: the verifier-facing public values.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ChildKey {
    pub child_alg: &'static str,
    /// Compressed secp256k1 public key (33 bytes).
    pub public_key: [u8; 33],
    /// `signing::address(public_key, "knirv")`.
    pub address: String,
}

fn push_field(info: &mut Vec<u8>, name: &str, value: &str) -> Result<()> {
    if value.is_empty() {
        return Err(Error::Validation(format!("child binding {name} is empty")));
    }
    let len = u32::try_from(value.len())
        .map_err(|_| Error::Validation(format!("child binding {name} too long")))?;
    info.extend_from_slice(&len.to_be_bytes());
    info.extend_from_slice(value.as_bytes());
    Ok(())
}

/// The HKDF `info` for a binding: u32-BE length-prefixed owner, grant id and
/// scope, then cap as u64 BE, then expiry as i64 BE. Fails closed on an empty
/// field, a zero cap or a non-positive expiry.
pub fn child_info(binding: &ChildBinding<'_>) -> Result<Vec<u8>> {
    if binding.cap_nrn == 0 {
        return Err(Error::Validation(
            "child binding cap_nrn must be non-zero".into(),
        ));
    }
    if binding.expires_at_unix <= 0 {
        return Err(Error::Validation(
            "child binding expires_at_unix must be positive".into(),
        ));
    }
    let mut info = Vec::new();
    push_field(&mut info, "owner_cortex_id", binding.owner_cortex_id)?;
    push_field(&mut info, "grant_id", binding.grant_id)?;
    push_field(&mut info, "record_scope", binding.record_scope)?;
    info.extend_from_slice(&binding.cap_nrn.to_be_bytes());
    info.extend_from_slice(&binding.expires_at_unix.to_be_bytes());
    Ok(info)
}

/// The child secret key for `binding`, derived from the 32-byte master secret.
/// The master must itself be a valid secp256k1 scalar. The 32-byte OKM is used
/// as the child scalar as-is; zero or a value `>= n` is an error (no reduction).
pub fn derive_child_secret(master: &[u8], binding: &ChildBinding<'_>) -> Result<SecretKey> {
    if master.len() != 32 {
        return Err(Error::Validation(format!(
            "master key must be 32 bytes, got {}",
            master.len()
        )));
    }
    SecretKey::from_slice(master)
        .map_err(|_| Error::Crypto("master key is not a valid secp256k1 scalar".into()))?;
    let info = child_info(binding)?;
    let prk = hkdf_sha256_extract(CHILD_KEY_SALT, master)?;
    let okm = hkdf_sha256_expand(&prk, &info, 32)?;
    SecretKey::from_slice(&okm)
        .map_err(|_| Error::Crypto("derived child scalar is out of range (fail closed)".into()))
}

/// The child public key and address for `binding`. `child_alg` must be
/// [`CHILD_ALG_SECP256K1`]; any other algorithm is refused.
pub fn derive_child_key(
    master: &[u8],
    binding: &ChildBinding<'_>,
    child_alg: &str,
) -> Result<ChildKey> {
    if child_alg != CHILD_ALG_SECP256K1 {
        return Err(Error::Validation(format!(
            "child_alg {child_alg:?} is not supported (secp256k1 only)"
        )));
    }
    let secret = derive_child_secret(master, binding)?;
    let encoded = secret.public_key().to_sec1_bytes();
    let public_key: [u8; 33] = encoded
        .as_ref()
        .try_into()
        .map_err(|_| Error::Crypto("compressed child public key must be 33 bytes".into()))?;
    let address = signing::address(&public_key, signing::KNIRV_ADDRESS_HRP)?;
    Ok(ChildKey {
        child_alg: CHILD_ALG_SECP256K1,
        public_key,
        address,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn unhex(s: &str) -> Vec<u8> {
        hex::decode(s).unwrap()
    }

    fn rfc_case(ikm: &str, salt: &str, info: &str, len: usize, prk: &str, okm: &str) {
        let got_prk = hkdf_sha256_extract(&unhex(salt), &unhex(ikm)).unwrap();
        assert_eq!(hex::encode(got_prk), prk);
        let got_okm = hkdf_sha256_expand(&got_prk, &unhex(info), len).unwrap();
        assert_eq!(hex::encode(got_okm), okm);
    }

    #[test]
    fn rfc5869_case1() {
        rfc_case(
            "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b",
            "000102030405060708090a0b0c",
            "f0f1f2f3f4f5f6f7f8f9",
            42,
            "077709362c2e32df0ddc3f0dc47bba6390b6c73bb50f9c3122ec844ad7c2b3e5",
            "3cb25f25faacd57a90434f64d0362f2a2d2d0a90cf1a5a4c5db02d56ecc4c5bf34007208d5b887185865",
        );
    }

    #[test]
    fn rfc5869_case2() {
        rfc_case(
            "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f\
             202122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f\
             404142434445464748494a4b4c4d4e4f",
            "606162636465666768696a6b6c6d6e6f707172737475767778797a7b7c7d7e7f\
             808182838485868788898a8b8c8d8e8f909192939495969798999a9b9c9d9e9f\
             a0a1a2a3a4a5a6a7a8a9aaabacadaeaf",
            "b0b1b2b3b4b5b6b7b8b9babbbcbdbebfc0c1c2c3c4c5c6c7c8c9cacbcccdcecf\
             d0d1d2d3d4d5d6d7d8d9dadbdcdddedfe0e1e2e3e4e5e6e7e8e9eaebecedeeef\
             f0f1f2f3f4f5f6f7f8f9fafbfcfdfeff",
            82,
            "06a6b88c5853361a06104c9ceb35b45cef760014904671014a193f40c15fc244",
            "b11e398dc80327a1c8e7f78c596a49344f012eda2d4efad8a050cc4c19afa97c\
             59045a99cac7827271cb41c65e590e09da3275600c2f09b8367793a9aca3db71\
             cc30c58179ec3e87c14c01d5c1f3434f1d87",
        );
    }

    #[test]
    fn rfc5869_case3() {
        rfc_case(
            "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b",
            "",
            "",
            42,
            "19ef24a32c717b167f33a91d6f648bdf96596776afdb6377ac434c1c293ccb04",
            "8da4e775a563c18f715f802a063c5a31b8a11f5c5ee1879ec3454e5f3c738d2d9d201395faa4b61a96c8",
        );
    }

    #[test]
    fn hkdf_expand_rejects_bad_lengths() {
        assert!(hkdf_sha256_expand(&[0u8; 31], b"", 32).is_err());
        assert!(hkdf_sha256_expand(&[0u8; 32], b"", 0).is_err());
        assert!(hkdf_sha256_expand(&[0u8; 32], b"", 255 * 32 + 1).is_err());
        assert_eq!(
            hkdf_sha256_expand(&[0u8; 32], b"", 255 * 32).unwrap().len(),
            255 * 32
        );
    }

    // Shared golden vector (the Go verifier fixture child_grant_vector_test.go
    // pins the same values).
    const GOLDEN_MASTER: &str = "0000000000000000000000000000000000000000000000000000000000000001";
    const GOLDEN_OWNER: &str = "cortex-owner-C";
    const GOLDEN_GRANT: &str = "grant-1";
    const GOLDEN_SCOPE: &str = "error_node";
    const GOLDEN_CAP: u64 = 10;
    const GOLDEN_EXPIRY: i64 = 1_900_000_000;
    const GOLDEN_CHILD_SECRET: &str =
        "32bd83eccb9077a059cfb3fc597bcb535c2d500a04fb5982d0a69d4bb77a5474";
    const GOLDEN_CHILD_PUB: &str =
        "030a5492ebc5b034fcffa1e8633bb7429c215a51b2071a28df1319023a5a68b715";
    const GOLDEN_CHILD_ADDR: &str = "knirv1cmlrx90v3c6tdazz6jkks8ssucnpascysx75p4";

    fn golden() -> ChildBinding<'static> {
        ChildBinding {
            owner_cortex_id: GOLDEN_OWNER,
            grant_id: GOLDEN_GRANT,
            record_scope: GOLDEN_SCOPE,
            cap_nrn: GOLDEN_CAP,
            expires_at_unix: GOLDEN_EXPIRY,
        }
    }

    #[test]
    fn golden_child_vector() {
        let master = unhex(GOLDEN_MASTER);
        let secret = derive_child_secret(&master, &golden()).unwrap();
        let key = derive_child_key(&master, &golden(), CHILD_ALG_SECP256K1).unwrap();
        assert_eq!(hex::encode(secret.to_bytes()), GOLDEN_CHILD_SECRET);
        assert_eq!(hex::encode(key.public_key), GOLDEN_CHILD_PUB);
        assert_eq!(key.address, GOLDEN_CHILD_ADDR);
        assert_eq!(key.child_alg, "secp256k1");
        assert_eq!(
            key.public_key,
            <[u8; 33]>::try_from(secret.public_key().to_sec1_bytes().as_ref()).unwrap()
        );
        assert_eq!(
            signing::address(&key.public_key, "knirv").unwrap(),
            key.address
        );
    }

    #[test]
    fn info_encoding_is_pinned() {
        let info = child_info(&golden()).unwrap();
        let mut want = Vec::new();
        for s in [GOLDEN_OWNER, GOLDEN_GRANT, GOLDEN_SCOPE] {
            want.extend_from_slice(&(s.len() as u32).to_be_bytes());
            want.extend_from_slice(s.as_bytes());
        }
        want.extend_from_slice(&GOLDEN_CAP.to_be_bytes());
        want.extend_from_slice(&GOLDEN_EXPIRY.to_be_bytes());
        assert_eq!(info, want);
    }

    #[test]
    fn every_bound_field_changes_the_child() {
        let master = unhex(GOLDEN_MASTER);
        let base = derive_child_key(&master, &golden(), CHILD_ALG_SECP256K1).unwrap();
        let mutants = [
            ChildBinding {
                owner_cortex_id: "cortex-owner-D",
                ..golden()
            },
            ChildBinding {
                grant_id: "grant-2",
                ..golden()
            },
            ChildBinding {
                record_scope: "idea_node",
                ..golden()
            },
            ChildBinding {
                cap_nrn: 11,
                ..golden()
            },
            ChildBinding {
                expires_at_unix: GOLDEN_EXPIRY + 1,
                ..golden()
            },
            // Length prefixes keep field boundaries: moving bytes between fields differs.
            ChildBinding {
                grant_id: "grant-1e",
                record_scope: "rror_node",
                ..golden()
            },
        ];
        for m in mutants {
            let k = derive_child_key(&master, &m, CHILD_ALG_SECP256K1).unwrap();
            assert_ne!(k.public_key, base.public_key, "{m:?}");
        }
        let other_master =
            unhex("0000000000000000000000000000000000000000000000000000000000000002");
        assert_ne!(
            derive_child_key(&other_master, &golden(), CHILD_ALG_SECP256K1)
                .unwrap()
                .public_key,
            base.public_key
        );
        assert_eq!(
            derive_child_key(&master, &golden(), CHILD_ALG_SECP256K1).unwrap(),
            base
        );
    }

    #[test]
    fn fails_closed_on_bad_input() {
        let master = unhex(GOLDEN_MASTER);
        let g = golden();
        let bad = [
            ChildBinding {
                owner_cortex_id: "",
                ..g
            },
            ChildBinding { grant_id: "", ..g },
            ChildBinding {
                record_scope: "",
                ..g
            },
            ChildBinding { cap_nrn: 0, ..g },
            ChildBinding {
                expires_at_unix: 0,
                ..g
            },
            ChildBinding {
                expires_at_unix: -1,
                ..g
            },
        ];
        for b in bad {
            assert!(
                derive_child_key(&master, &b, CHILD_ALG_SECP256K1).is_err(),
                "{b:?}"
            );
        }
        assert!(derive_child_key(&master, &g, "ml-dsa-65").is_err());
        assert!(derive_child_key(&master, &g, "").is_err());
        assert!(derive_child_key(&master, &g, "SECP256K1").is_err());
        assert!(derive_child_key(&master[..31], &g, CHILD_ALG_SECP256K1).is_err());
        assert!(derive_child_key(&[0u8; 33], &g, CHILD_ALG_SECP256K1).is_err());
        assert!(derive_child_key(&[0u8; 32], &g, CHILD_ALG_SECP256K1).is_err());
        assert!(derive_child_key(&[0xffu8; 32], &g, CHILD_ALG_SECP256K1).is_err());
    }
}
