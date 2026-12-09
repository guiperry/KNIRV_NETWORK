// knirv.dve parity (D6A-1). Every case in testvectors/signing/knirv_dve_v1.json must
// give the same verdict here as in go-package/signing (TestDveVectors) and in the
// TypeScript package (npm-package/scripts/test-dve-vectors.mjs).

use base64::{engine::general_purpose::STANDARD as BASE64, Engine};
use knirv_sdk::signing::{
    verify_message, verify_message_payload, SignedMessageEnvelope, DVE_DOMAIN,
    PURPOSE_DVE_CAPSULE, PURPOSE_DVE_ERROR_COMMIT, PURPOSE_DVE_EVIDENCE_BUNDLE,
    PURPOSE_DVE_LEASE_EVENT, PURPOSE_DVE_VALIDATION_RESULT, PURPOSE_DVE_VISIT_CREDENTIAL,
    PURPOSE_DVE_SESSION_PAIR,
};
use serde_json::Value;

const VECTORS: &str = include_str!("../../testvectors/signing/knirv_dve_v1.json");

fn text<'a>(value: &'a Value, key: &str) -> &'a str {
    value[key].as_str().unwrap_or_else(|| panic!("{key} is not a string"))
}

#[test]
fn dve_domain_constants() {
    assert_eq!(DVE_DOMAIN, "knirv.dve");
    assert_eq!(PURPOSE_DVE_EVIDENCE_BUNDLE, "evidence-bundle");
    assert_eq!(PURPOSE_DVE_VALIDATION_RESULT, "validation-result");
    assert_eq!(PURPOSE_DVE_ERROR_COMMIT, "error-commit");
    assert_eq!(PURPOSE_DVE_CAPSULE, "capsule");
    assert_eq!(PURPOSE_DVE_VISIT_CREDENTIAL, "visit-credential");
    assert_eq!(PURPOSE_DVE_LEASE_EVENT, "lease-event");
    assert_eq!(PURPOSE_DVE_SESSION_PAIR, "session-pair");
}

#[test]
fn dve_vectors() {
    let file: Value = serde_json::from_str(VECTORS).expect("knirv_dve_v1.json parses");
    let domain = text(&file, "domain");
    let chain = text(&file, "chain_id");
    let now = file["now_unix"].as_u64().expect("now_unix is u64");
    for case in file["cases"].as_array().expect("cases is an array") {
        let name = text(case, "name");
        let s = &case["signed"];
        let signed = SignedMessageEnvelope {
            envelope: text(s, "envelope_base64").to_string(),
            signature: text(s, "signature_base64").to_string(),
            public_key: text(s, "public_key_base64").to_string(),
            address: text(s, "address").to_string(),
        };
        let payload = BASE64
            .decode(text(case, "payload_base64"))
            .unwrap_or_else(|e| panic!("case {name}: payload is not base64: {e}"));
        let nonce = text(case, "nonce");
        let purpose = text(case, "verify_purpose");
        let verdict = verify_message(&signed, domain, purpose, chain, nonce, now)
            .and_then(|_| verify_message_payload(&signed, domain, purpose, chain, &payload, now));
        match text(case, "expect") {
            "accept" => assert!(verdict.is_ok(), "case {name}: expected accept, got {:?}", verdict.err()),
            "reject" => assert!(verdict.is_err(), "case {name}: expected reject, verified"),
            other => panic!("case {name}: unknown expect {other}"),
        }
    }
}
