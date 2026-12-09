// Archival verify-at-issue path (U22). These exercise
// `knirv_sdk::signing::verify_message_at_issue` — the additive archival verifier
// that checks a signed message against its own issued-at time rather than a
// caller-supplied "now". The existing `verify_message` path is unchanged and is
// covered elsewhere; this file only covers behaviour 1 (and the only reachable
// window failure from behaviour 2, since the function takes no `now`).
//
// Synthetic fixtures only: a fixed 32-byte test key, no live data.

use knirv_sdk::signing::{
    sign_message_envelope, verify_message_at_issue, MessageEnvelope, MESSAGE_SCHEMA_VERSION,
    SignedMessageEnvelope,
};

const TEST_KEY: [u8; 32] = [
    0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x00,
    0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10,
];

const DOMAIN: &str = "knirv.controller";
const PURPOSE: &str = "cli-sign";
const CHAIN: &str = "knirv-testnet-1";
const NONCE: &str = "at-issue-rust";

fn envelope(issued_at: u64, expires_at: u64) -> MessageEnvelope {
    MessageEnvelope {
        schema_version: Some(MESSAGE_SCHEMA_VERSION.to_string()),
        domain: DOMAIN.to_string(),
        purpose: PURPOSE.to_string(),
        chain_id: CHAIN.to_string(),
        nonce: NONCE.to_string(),
        issued_at_unix: issued_at,
        expires_at_unix: expires_at,
        payload: Some(b"approve".to_vec()),
    }
}

// (a) An envelope that is valid at its issued-at time verifies, even though it
// would be long expired if checked "now".
#[test]
fn verifies_envelope_at_its_issue_time() {
    let env = envelope(1_000, 2_000);
    let signed = sign_message_envelope(&TEST_KEY, &env).expect("sign");
    verify_message_at_issue(&signed, DOMAIN, PURPOSE, CHAIN, NONCE)
        .expect("valid at issue time");
}

// (b) Tampering the envelope's issued-at time invalidates the signature. We keep
// the signature produced for an envelope issued at 1000 but substitute the
// envelope of an otherwise-identical message issued at 1500 (still inside the
// validity window, so the window check passes and only the signature check
// fires). The verifier must report a signature failure, not a domain/window one.
#[test]
fn tampered_issued_at_invalidates_signature() {
    let signed_a = sign_message_envelope(&TEST_KEY, &envelope(1_000, 2_000)).expect("sign a");
    let signed_b = sign_message_envelope(&TEST_KEY, &envelope(1_500, 2_000)).expect("sign b");

    let mut tampered = signed_a;
    tampered.envelope = signed_b.envelope; // envelope now claims issued_at = 1500

    let err = verify_message_at_issue(&tampered, DOMAIN, PURPOSE, CHAIN, NONCE)
        .expect_err("tampered envelope must fail");
    assert!(
        err.to_string().contains("signature"),
        "expected signature error, got: {err}"
    );
}

// (c) Wrong expected domain is rejected before the signature is even checked.
#[test]
fn wrong_domain_is_rejected() {
    let env = envelope(1_000, 2_000);
    let signed = sign_message_envelope(&TEST_KEY, &env).expect("sign");
    let err =
        verify_message_at_issue(&signed, "wrong.domain", PURPOSE, CHAIN, NONCE).expect_err("reject");
    assert!(
        err.to_string().contains("domain"),
        "expected domain error, got: {err}"
    );
}

// (d) An envelope issued *after* it expires (expires_at < issued_at) is refused
// at signing time: marshal_message_envelope rejects the inverted window before
// any signature is produced, so no signed inverted envelope exists to verify.
// The window check that matters here is therefore the sign-side one; this test
// asserts that rejection. verify_message_at_issue cannot be given a signed
// inverted envelope through this file's helpers, so no verify-side assertion
// is made for this case.
#[test]
fn inverted_window_is_rejected_at_issue_time() {
    let env = envelope(2_000, 1_000); // issued after it expires
    let err = sign_message_envelope(&TEST_KEY, &env).expect_err("inverted window must not sign");
    assert!(
        err.to_string().contains("validation error"),
        "expected validation error, got: {err}"
    );
    assert!(
        err.to_string().contains("window"),
        "expected window error, got: {err}"
    );
}

// The existing verify path is untouched: a helper to keep the imported type used
// and document that SignedMessageEnvelope is what the archival path consumes.
#[allow(dead_code)]
fn _assert_signed_type(_: &SignedMessageEnvelope) {}
