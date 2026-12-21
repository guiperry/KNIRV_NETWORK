//! The single unlock entry of the SDK core (§4.2 "One decryptor", "Digest-checked
//! load"). Every `.cortex` / key-file unlock goes through [`unlock`]; every WASM
//! module goes through [`load_verified_module`] before it is instantiated.

use crate::error::{Error, Result};
use crate::secrets::{self, Secret};
use crate::wasm_modules::WasmModule;

/// Checks WASM bytes against the signed manifest before they may run.
///
/// Refuses, in order: wrong length, missing `\0asm` magic, SHA-256 not equal to the
/// manifest digest, and any missing ABI export. The bytes are returned unchanged
/// so the caller instantiates exactly what was checked (no re-read from disk).
pub fn load_verified_module(module: WasmModule, bytes: &[u8]) -> Result<&[u8]> {
    module
        .verify(bytes)
        .map_err(|reason| Error::Crypto(format!("module {}: {reason}", module.id())))?;
    Ok(bytes)
}

/// Unlocks an encrypted file and returns its inner plaintext. The envelope is
/// authenticated (AES-GCM) before the plaintext is returned; a wrong secret or a
/// corrupted file fails without partial output.
pub fn unlock(file: &[u8], secret: Secret<'_>) -> Result<Vec<u8>> {
    secrets::decrypt_with(file, secret)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn embedded_crypto_core_passes_the_digest_check() {
        let bytes = WasmModule::CryptoCore.bytes();
        assert!(load_verified_module(WasmModule::CryptoCore, bytes).is_ok());
    }

    #[test]
    fn a_single_flipped_byte_is_refused() {
        let mut bytes = WasmModule::CryptoCore.bytes().to_vec();
        let last = bytes.len() - 1;
        bytes[last] ^= 0x01;
        let err = load_verified_module(WasmModule::CryptoCore, &bytes).unwrap_err();
        assert!(err.to_string().contains("crypto-core"), "{err}");
    }

    #[test]
    fn bytes_for_another_module_are_refused() {
        let bytes = WasmModule::ProofVerifier.bytes();
        assert!(load_verified_module(WasmModule::CryptoCore, bytes).is_err());
    }

    #[test]
    fn unlock_refuses_non_envelope_input() {
        assert!(unlock(b"not an envelope", Secret::Password(b"pw")).is_err());
    }
}
