// T-669 P1 (Rust core, the source of truth): relay end-to-end crypto against the shared vectors in
// testvectors/relaye2e/relay_e2e_v1.json. The same file drives the Go and TS mirrors.
// A missing vector file is a compile error naming the path (include_str!), never a silent skip.
#![cfg(feature = "relay-e2e")]

use knirv_sdk::relay_e2e::{
    derive_direction_keys, open_frame, pin_peer_key, seal_frame, shared_secret, FrameBinding,
};
use serde_json::Value;
use std::collections::BTreeMap;

const VECTORS: &str = include_str!("../../testvectors/relaye2e/relay_e2e_v1.json");

fn doc() -> Value {
    serde_json::from_str(VECTORS).expect("relay_e2e_v1.json parses")
}

fn vector(name: &str) -> Value {
    doc()["vectors"]
        .as_array()
        .expect("vectors array")
        .iter()
        .find(|v| v["name"] == name)
        .unwrap_or_else(|| panic!("vector {name} missing"))
        .clone()
}

fn bytes(v: &Value, field: &str) -> Vec<u8> {
    hex::decode(v[field].as_str().unwrap_or_else(|| panic!("field {field} missing"))).expect("hex")
}

fn key32(v: &Value, field: &str) -> [u8; 32] {
    bytes(v, field).try_into().expect("32 bytes")
}

fn binding<'a>(v: &'a Value) -> FrameBinding<'a> {
    FrameBinding {
        pairing_id: v["pairing_id"].as_str().unwrap(),
        capability: v["capability"].as_str().unwrap(),
        seq: v["seq"].as_u64().unwrap(),
    }
}

#[test]
fn keypair_public_key_matches_rfc7748_vector() {
    let v = vector("keypair");
    assert_eq!(knirv_sdk::relay_e2e::public_key(&key32(&v, "private_key")).to_vec(), bytes(&v, "public_key"));
}

#[test]
fn keypair_public_key_agrees_with_shared_secret() {
    let a = [0x11u8; 32];
    let b = [0x22u8; 32];
    let pa = knirv_sdk::relay_e2e::public_key(&a);
    let pb = knirv_sdk::relay_e2e::public_key(&b);
    assert_eq!(shared_secret(&a, &pb).unwrap(), shared_secret(&b, &pa).unwrap());
}

#[test]
fn kex_is_symmetric_and_matches_vector() {
    let v = vector("kex");
    let ab = shared_secret(&key32(&v, "alice_priv"), &key32(&v, "bob_pub")).unwrap();
    let ba = shared_secret(&key32(&v, "bob_priv"), &key32(&v, "alice_pub")).unwrap();
    assert_eq!(ab.to_vec(), bytes(&v, "shared_secret"));
    assert_eq!(ab, ba);
}

#[test]
fn kdf_matches_vector() {
    let v = vector("kdf");
    let keys = derive_direction_keys(&key32(&v, "shared_secret"), v["pairing_id"].as_str().unwrap()).unwrap();
    assert_eq!(keys.cli_to_ctrl.to_vec(), bytes(&v, "cli_to_ctrl_key"));
    assert_eq!(keys.ctrl_to_cli.to_vec(), bytes(&v, "ctrl_to_cli_key"));
}

#[test]
fn seal_open_roundtrip_matches_vector_bytes() {
    let v = vector("seal_open_roundtrip");
    let key = key32(&v, "key");
    let b = binding(&v);
    let ct = seal_frame(&key, &b, &bytes(&v, "plaintext")).unwrap();
    assert_eq!(ct, bytes(&v, "ciphertext"), "seal must match the vector byte for byte");
    assert_eq!(open_frame(&key, &b, &ct).unwrap(), bytes(&v, "plaintext"));
}

#[test]
fn failure_paths_fail_to_open() {
    for name in ["tamper_ciphertext", "wrong_key", "replay_seq", "aad_mismatch_capability", "aad_mismatch_pairing"] {
        let v = vector(name);
        assert!(open_frame(&key32(&v, "key"), &binding(&v), &bytes(&v, "ciphertext")).is_err(), "{name} must fail");
    }
}

#[test]
fn relay_cannot_decrypt_with_any_derivable_key() {
    let v = vector("relay_cannot_decrypt");
    let ct = bytes(&v, "ciphertext");
    let b = binding(&v);
    for k in v["attempt_keys"].as_array().unwrap() {
        let key: [u8; 32] = hex::decode(k.as_str().unwrap()).unwrap().try_into().unwrap();
        assert!(open_frame(&key, &b, &ct).is_err(), "relay-derivable key must not open the frame");
    }
}

#[test]
fn positive_control_both_endpoints_open() {
    let pc = vector("positive_control");
    let kex = vector("kex");
    let s1 = shared_secret(&key32(&pc, "alice_priv"), &key32(&kex, "bob_pub")).unwrap();
    let s2 = shared_secret(&key32(&pc, "bob_priv"), &key32(&kex, "alice_pub")).unwrap();
    let k1 = derive_direction_keys(&s1, pc["pairing_id"].as_str().unwrap()).unwrap();
    let k2 = derive_direction_keys(&s2, pc["pairing_id"].as_str().unwrap()).unwrap();
    assert_eq!(k1.cli_to_ctrl, k2.cli_to_ctrl);
    assert_eq!(open_frame(&k2.cli_to_ctrl, &binding(&pc), &bytes(&pc, "ciphertext")).unwrap(), bytes(&pc, "plaintext"));
}

#[test]
fn relay_swaps_key_cases_match_vector() {
    for c in doc()["relay_swaps_key"]["cases"].as_array().unwrap() {
        let name = c["name"].as_str().unwrap();
        let mut pins: BTreeMap<String, [u8; 32]> = c["pins_before"]
            .as_object()
            .unwrap()
            .iter()
            .map(|(k, v)| (k.clone(), hex::decode(v.as_str().unwrap()).unwrap().try_into().unwrap()))
            .collect();
        let incoming: [u8; 32] = hex::decode(c["incoming_e2e_public_key"].as_str().unwrap()).unwrap().try_into().unwrap();
        let sig = c["signature_valid"].as_bool();
        let result = pin_peer_key(&mut pins, c["pairing_id"].as_str().unwrap(), &incoming, sig);
        match c["expect"].as_str().unwrap() {
            "accept" => assert!(result.is_ok(), "{name}: refused"),
            "refuse" => assert!(result.is_err(), "{name}: accepted"),
            other => panic!("{name}: unknown expect {other}"),
        }
        let after: BTreeMap<String, String> = pins.iter().map(|(k, v)| (k.clone(), hex::encode(v))).collect();
        let want: BTreeMap<String, String> = c["pins_after"]
            .as_object()
            .unwrap()
            .iter()
            .map(|(k, v)| (k.clone(), v.as_str().unwrap().to_string()))
            .collect();
        assert_eq!(after, want, "{name}: pins after");
    }
}
