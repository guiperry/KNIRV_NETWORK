// Delivery receipt parity (T-235 K0). Every case in
// testvectors/signing/delivery_receipt_v1.json must give the same result code here as
// in go-package/signing (TestDeliveryReceiptVectors) and in the TypeScript package
// (npm-package/scripts/test-delivery-receipt.mjs).
//
// Synthetic fixtures only: the provider key in the vector file is a test key.

use base64::{engine::general_purpose::STANDARD as BASE64, Engine};
use knirv_sdk::signing::{
    canonical_delivery_receipt, check_delivery_receipt_window, delivery_receipt_envelope,
    sign_delivery_receipt, verify_delivery_receipt, verify_delivery_receipt_detail, DeliveryReceipt,
    DeliveryReceiptFailure, DeliveryReceiptRecord, CHAIN_DOMAIN, DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS,
    DELIVERY_RECEIPT_SCHEMA, MAX_DELIVERY_RECEIPT_AGE_SECONDS, MAX_RECEIPT_AMOUNT_DIGITS,
    PURPOSE_DELIVERY_RECEIPT,
};
use serde_json::Value;

const VECTORS: &str = include_str!("../../testvectors/signing/delivery_receipt_v1.json");

fn vectors() -> Value {
    serde_json::from_str(VECTORS).expect("delivery_receipt_v1.json parses")
}

fn text<'a>(value: &'a Value, key: &str) -> &'a str {
    value[key].as_str().unwrap_or_else(|| panic!("{key} is not a string"))
}

fn record(case: &Value) -> DeliveryReceiptRecord {
    serde_json::from_value(case["record"].clone())
        .unwrap_or_else(|e| panic!("case {}: record does not parse: {e}", text(case, "name")))
}

fn expected_provider(case: &Value) -> Vec<u8> {
    BASE64
        .decode(text(case, "expected_provider_base64"))
        .expect("expected_provider_base64 is base64")
}

fn provider_key(file: &Value) -> [u8; 32] {
    let hex = text(file, "provider_private_key_hex");
    assert_eq!(hex.len(), 64, "provider_private_key_hex length");
    let mut key = [0u8; 32];
    for (i, byte) in key.iter_mut().enumerate() {
        *byte = u8::from_str_radix(&hex[2 * i..2 * i + 2], 16).expect("provider key is hex");
    }
    key
}

fn code_of(case: &Value) -> &'static str {
    match verify_delivery_receipt_detail(
        &record(case),
        &expected_provider(case),
        text(case, "chain_id"),
        case["now_unix"].as_i64().expect("now_unix"),
    ) {
        Ok(()) => "ok",
        Err(failure) => failure.code(),
    }
}

#[test]
fn vector_file_names_the_constants_this_build_uses() {
    let file = vectors();
    assert_eq!(text(&file, "schema_version"), "knirv.testvector.delivery_receipt.v1");
    assert_eq!(text(&file, "domain"), CHAIN_DOMAIN);
    assert_eq!(text(&file, "purpose"), PURPOSE_DELIVERY_RECEIPT);
    assert_eq!(text(&file, "receipt_schema"), DELIVERY_RECEIPT_SCHEMA);
    assert_eq!(file["max_age_seconds"].as_i64(), Some(MAX_DELIVERY_RECEIPT_AGE_SECONDS));
    assert_eq!(file["clock_skew_seconds"].as_i64(), Some(DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS));
    assert_eq!(file["max_amount_digits"].as_u64(), Some(MAX_RECEIPT_AMOUNT_DIGITS as u64));
}

#[test]
fn every_vector_case_reports_its_code() {
    let file = vectors();
    let cases = file["cases"].as_array().expect("cases");
    assert!(cases.len() >= 20, "expected the full case list, got {}", cases.len());
    let mut failures = Vec::new();
    for case in cases {
        let got = code_of(case);
        let want = text(case, "expect");
        if got != want {
            failures.push(format!("{}: got {got}, want {want}", text(case, "name")));
        }
    }
    assert!(failures.is_empty(), "delivery receipt vector mismatches:\n{}", failures.join("\n"));
}

/// The cases K1 depends on, pinned by name so a renamed or dropped case cannot pass silently.
#[test]
fn acceptance_cases_are_present_and_refused() {
    let file = vectors();
    let cases = file["cases"].as_array().expect("cases");
    let find = |name: &str| {
        cases
            .iter()
            .find(|c| text(c, "name") == name)
            .unwrap_or_else(|| panic!("vector case {name} is missing"))
    };
    assert_eq!(code_of(find("valid")), "ok");
    assert_eq!(code_of(find("valid_amount_78_digits")), "ok");
    assert_eq!(code_of(find("expired")), DeliveryReceiptFailure::Expired.code());
    assert_eq!(code_of(find("future_delivery")), DeliveryReceiptFailure::Future.code());
    assert_eq!(code_of(find("tampered_amount")), DeliveryReceiptFailure::BadSignature.code());
    assert_eq!(code_of(find("wrong_expected_provider")), DeliveryReceiptFailure::WrongProvider.code());
    assert_eq!(code_of(find("provider_field_not_signer")), DeliveryReceiptFailure::WrongProvider.code());
    assert_eq!(code_of(find("no_expected_provider")), DeliveryReceiptFailure::NoProvider.code());
    assert_eq!(code_of(find("amount_leading_zero")), DeliveryReceiptFailure::Amount.code());
    assert_eq!(code_of(find("amount_79_digits")), DeliveryReceiptFailure::Amount.code());
    assert_eq!(code_of(find("high_s_signature")), DeliveryReceiptFailure::BadSignature.code());
}

#[test]
fn canonical_bytes_match_the_go_form() {
    let file = vectors();
    let mut checked = 0;
    for case in file["cases"].as_array().expect("cases") {
        let Some(want) = case["canonical_base64"].as_str() else { continue };
        let want = BASE64.decode(want).expect("canonical_base64");
        let got = canonical_delivery_receipt(&record(case).receipt);
        assert_eq!(
            String::from_utf8_lossy(&got),
            String::from_utf8_lossy(&want),
            "case {}: canonical bytes differ from the Go form",
            text(case, "name")
        );
        checked += 1;
    }
    assert!(checked >= 4, "expected canonical bytes for at least four cases, got {checked}");
}

/// Signing is deterministic (RFC 6979, low-S), so signing the vector's receipt with the
/// vector's test key must reproduce the transported record exactly.
#[test]
fn signing_the_vector_receipt_reproduces_the_record() {
    let file = vectors();
    let key = provider_key(&file);
    let mut checked = 0;
    for case in file["cases"].as_array().expect("cases") {
        if case["canonical_base64"].is_null() {
            continue;
        }
        let want = record(case);
        let got = sign_delivery_receipt(&key, text(case, "chain_id"), &want.receipt)
            .unwrap_or_else(|e| panic!("case {}: sign: {e}", text(case, "name")));
        assert_eq!(got.signed.envelope, want.signed.envelope, "case {}: envelope", text(case, "name"));
        assert_eq!(got.signed.signature, want.signed.signature, "case {}: signature", text(case, "name"));
        assert_eq!(got.signed.public_key, want.signed.public_key, "case {}: public key", text(case, "name"));
        assert_eq!(got.signed.address, want.signed.address, "case {}: address", text(case, "name"));
        assert_eq!(got.signed.public_key, text(&file, "provider_public_key_base64"));
        checked += 1;
    }
    assert!(checked >= 4, "expected at least four signable cases, got {checked}");
}

fn hex_of(bytes: &[u8]) -> String {
    bytes.iter().map(|b| format!("{b:02x}")).collect()
}

fn sample(provider_hex: &str, delivered: i64) -> DeliveryReceipt {
    DeliveryReceipt {
        schema: DELIVERY_RECEIPT_SCHEMA.into(),
        receipt_id: "rcpt-rust-1".into(),
        ticket_id: "tkt-0001".into(),
        connection_id: "conn-1".into(),
        resource: "knirv://cortex/c1/stem/s1".into(),
        action: "invoke".into(),
        call_id: "call-1".into(),
        amount_base_units: "1500".into(),
        delivered_at_unix: delivered,
        provider: provider_hex.into(),
    }
}

#[test]
fn canonical_form_escapes_like_go_and_keeps_the_amount_a_string() {
    let mut receipt = sample("02aa", 1_800_000_000);
    receipt.resource = "a<b>&c\u{2028}\u{2029}\u{08}\u{0c}\n\r\t\u{01}\u{7f}\"\\é".into();
    receipt.amount_base_units = "18446744073709551616".into();
    let got = String::from_utf8(canonical_delivery_receipt(&receipt)).unwrap();
    let want = concat!(
        r#"{"schema":"knirv.delivery_receipt.v1","receipt_id":"rcpt-rust-1","ticket_id":"tkt-0001","#,
        r#""connection_id":"conn-1","resource":"a\u003cb\u003e\u0026c\u2028\u2029\b\f\n\r\t\u0001"#,
        "\u{7f}",
        r#"\"\\é","action":"invoke","call_id":"call-1","amount_base_units":"18446744073709551616","#,
        r#""delivered_at":1800000000,"provider":"02aa"}"#,
    );
    assert_eq!(got, want);
}

#[test]
fn round_trip_and_refusals_without_the_vector_file() {
    let key = [0x22u8; 32];
    let delivered = 1_800_000_000i64;
    // The provider key is derived by signing once, so the receipt names the real signer.
    let probe = sign_delivery_receipt(&key, "knirv-test-1", &sample("02aa", delivered));
    assert!(probe.is_err(), "a receipt naming another key must not sign");
    let first = {
        // Learn the signer's public key from a signature over a placeholder envelope.
        let envelope = delivery_receipt_envelope("knirv-test-1", &sample("02aa", delivered)).unwrap();
        knirv_sdk::signing::sign_message_envelope(&key, &envelope).unwrap()
    };
    let provider = BASE64.decode(&first.public_key).unwrap();
    let record = sign_delivery_receipt(&key, "knirv-test-1", &sample(&hex_of(&provider), delivered)).unwrap();
    verify_delivery_receipt(&record, &provider, "knirv-test-1", delivered + 60).unwrap();

    fn detail(
        r: &DeliveryReceiptRecord,
        provider: &[u8],
        at: i64,
    ) -> Result<(), DeliveryReceiptFailure> {
        verify_delivery_receipt_detail(r, provider, "knirv-test-1", at)
    }
    assert_eq!(detail(&record, &[], delivered), Err(DeliveryReceiptFailure::NoProvider));
    assert_eq!(detail(&record, &[0x02; 33], delivered), Err(DeliveryReceiptFailure::WrongProvider));
    assert_eq!(
        detail(&record, &provider, delivered + MAX_DELIVERY_RECEIPT_AGE_SECONDS),
        Err(DeliveryReceiptFailure::Expired)
    );
    assert_eq!(detail(&record, &provider, delivered - 31), Err(DeliveryReceiptFailure::Future));
    assert_eq!(detail(&record, &provider, delivered - 30), Ok(()));

    let mut edited = record.clone();
    edited.receipt.amount_base_units = "9999".into();
    assert_eq!(detail(&edited, &provider, delivered), Err(DeliveryReceiptFailure::BadSignature));

    let mut unsigned = record.clone();
    unsigned.signed.signature.clear();
    assert_eq!(detail(&unsigned, &provider, delivered), Err(DeliveryReceiptFailure::Unsigned));

    // The crate-error form carries the Go error text.
    let err = verify_delivery_receipt(&record, &[], "knirv-test-1", delivered).unwrap_err();
    assert!(err.to_string().contains(DeliveryReceiptFailure::NoProvider.message()), "{err}");
}

#[test]
fn issuing_refuses_a_bad_shape() {
    let delivered = 1_800_000_000i64;
    let mut bad_amount = sample("02aa", delivered);
    bad_amount.amount_base_units = "01".into();
    let err = delivery_receipt_envelope("knirv-test-1", &bad_amount).unwrap_err();
    assert!(err.to_string().contains(DeliveryReceiptFailure::Amount.message()), "{err}");

    let mut no_call = sample("02aa", delivered);
    no_call.call_id.clear();
    let err = delivery_receipt_envelope("knirv-test-1", &no_call).unwrap_err();
    assert!(err.to_string().contains(DeliveryReceiptFailure::Fields.message()), "{err}");

    // The widest legal amount and the exact age boundary.
    let mut wide = sample("02aa", delivered);
    wide.amount_base_units = "9".repeat(MAX_RECEIPT_AMOUNT_DIGITS);
    delivery_receipt_envelope("knirv-test-1", &wide).unwrap();
    let ok = sample("02aa", delivered);
    assert_eq!(
        check_delivery_receipt_window(&ok, delivered + MAX_DELIVERY_RECEIPT_AGE_SECONDS - 1, 0),
        Ok(())
    );
    assert_eq!(
        check_delivery_receipt_window(&ok, delivered + MAX_DELIVERY_RECEIPT_AGE_SECONDS, 0),
        Err(DeliveryReceiptFailure::Expired)
    );
}
