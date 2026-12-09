// Resource ticket parity (M3). Every case in
// testvectors/signing/resource_ticket_v1.json must give the same result code here as
// in go-package/signing (TestResourceTicketVectors) and in the TypeScript package
// (npm-package/scripts/test-resource-ticket.mjs).
//
// Synthetic fixtures only: the root key in the vector file is a test key.

use base64::{engine::general_purpose::STANDARD as BASE64, Engine};
use knirv_sdk::signing::{
    canonical_resource_ticket, check_resource_ticket_window, resource_ticket_envelope,
    sign_resource_ticket, verify_resource_ticket, verify_resource_ticket_detail, ResourceTicket,
    ResourceTicketFailure, ResourceTicketRecord, CHAIN_DOMAIN, MAX_RESOURCE_TICKET_LIFETIME_SECONDS,
    PURPOSE_RESOURCE_TICKET, RESOURCE_TICKET_CLOCK_SKEW_SECONDS, RESOURCE_TICKET_SCHEMA,
};
use serde_json::Value;

const VECTORS: &str = include_str!("../../testvectors/signing/resource_ticket_v1.json");

fn vectors() -> Value {
    serde_json::from_str(VECTORS).expect("resource_ticket_v1.json parses")
}

fn text<'a>(value: &'a Value, key: &str) -> &'a str {
    value[key].as_str().unwrap_or_else(|| panic!("{key} is not a string"))
}

fn record(case: &Value) -> ResourceTicketRecord {
    serde_json::from_value(case["record"].clone())
        .unwrap_or_else(|e| panic!("case {}: record does not parse: {e}", text(case, "name")))
}

fn roots(case: &Value) -> Vec<Vec<u8>> {
    case["trusted_roots_base64"]
        .as_array()
        .expect("trusted_roots_base64 is an array")
        .iter()
        .map(|k| BASE64.decode(k.as_str().expect("root key is a string")).expect("root key is base64"))
        .collect()
}

fn root_key(file: &Value) -> [u8; 32] {
    let hex = text(file, "root_private_key_hex");
    assert_eq!(hex.len(), 64, "root_private_key_hex length");
    let mut key = [0u8; 32];
    for (i, byte) in key.iter_mut().enumerate() {
        *byte = u8::from_str_radix(&hex[2 * i..2 * i + 2], 16).expect("root key is hex");
    }
    key
}

fn code_of(case: &Value) -> &'static str {
    match verify_resource_ticket_detail(
        &record(case),
        &roots(case),
        text(case, "chain_id"),
        case["min_epoch"].as_u64().expect("min_epoch"),
        case["now_unix"].as_i64().expect("now_unix"),
    ) {
        Ok(()) => "ok",
        Err(failure) => failure.code(),
    }
}

#[test]
fn vector_file_names_the_constants_this_build_uses() {
    let file = vectors();
    assert_eq!(text(&file, "schema_version"), "knirv.testvector.resource_ticket.v1");
    assert_eq!(text(&file, "domain"), CHAIN_DOMAIN);
    assert_eq!(text(&file, "purpose"), PURPOSE_RESOURCE_TICKET);
    assert_eq!(text(&file, "ticket_schema"), RESOURCE_TICKET_SCHEMA);
    assert_eq!(file["max_lifetime_seconds"].as_i64(), Some(MAX_RESOURCE_TICKET_LIFETIME_SECONDS));
    assert_eq!(file["clock_skew_seconds"].as_i64(), Some(RESOURCE_TICKET_CLOCK_SKEW_SECONDS));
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
    assert!(failures.is_empty(), "resource ticket vector mismatches:\n{}", failures.join("\n"));
}

/// The four refusals the M3 acceptance names, pinned by name so a renamed or
/// dropped case cannot pass silently.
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
    assert_eq!(code_of(find("expired")), ResourceTicketFailure::Expired.code());
    assert_eq!(code_of(find("wrong_audience")), ResourceTicketFailure::BadSignature.code());
    assert_eq!(code_of(find("untrusted_root")), ResourceTicketFailure::WrongSigner.code());
    assert_eq!(code_of(find("old_epoch")), ResourceTicketFailure::Epoch.code());
}

#[test]
fn canonical_bytes_match_the_go_form() {
    let file = vectors();
    let mut checked = 0;
    for case in file["cases"].as_array().expect("cases") {
        let Some(want) = case["canonical_base64"].as_str() else { continue };
        let want = BASE64.decode(want).expect("canonical_base64");
        let got = canonical_resource_ticket(&record(case).ticket);
        assert_eq!(
            String::from_utf8_lossy(&got),
            String::from_utf8_lossy(&want),
            "case {}: canonical bytes differ from the Go form",
            text(case, "name")
        );
        checked += 1;
    }
    assert!(checked >= 2, "expected canonical bytes for at least two cases, got {checked}");
}

/// Signing is deterministic (RFC 6979, low-S), so signing the vector's ticket with the
/// vector's test key must reproduce the transported record exactly.
#[test]
fn signing_the_vector_ticket_reproduces_the_record() {
    let file = vectors();
    let key = root_key(&file);
    let mut checked = 0;
    for case in file["cases"].as_array().expect("cases") {
        if case["canonical_base64"].is_null() {
            continue;
        }
        let want = record(case);
        let got = sign_resource_ticket(&key, text(case, "chain_id"), &want.ticket)
            .unwrap_or_else(|e| panic!("case {}: sign: {e}", text(case, "name")));
        assert_eq!(got.signed.envelope, want.signed.envelope, "case {}: envelope", text(case, "name"));
        assert_eq!(got.signed.signature, want.signed.signature, "case {}: signature", text(case, "name"));
        assert_eq!(got.signed.public_key, want.signed.public_key, "case {}: public key", text(case, "name"));
        assert_eq!(got.signed.address, want.signed.address, "case {}: address", text(case, "name"));
        assert_eq!(got.signed.public_key, text(&file, "root_public_key_base64"));
        checked += 1;
    }
    assert!(checked >= 2, "expected at least two signable cases, got {checked}");
}

fn sample(now: i64, ttl: i64) -> ResourceTicket {
    ResourceTicket {
        schema: RESOURCE_TICKET_SCHEMA.into(),
        ticket_id: "tkt-rust-1".into(),
        resource: "knirv://cortex/c1/stem/s1".into(),
        action: "invoke".into(),
        cortex_id: "c1".into(),
        grant_id: String::new(),
        connection_id: "conn-1".into(),
        holder_pubkey: "02aa".into(),
        audience: "gateway".into(),
        max_spend_nrn: 100,
        max_uses: 3,
        root_epoch: 7,
        issued_at_unix: now,
        expires_at_unix: now + ttl,
    }
}

#[test]
fn canonical_form_escapes_like_go_and_keeps_64_bit_integers_exact() {
    let mut ticket = sample(1_800_000_000, 60);
    ticket.resource = "a<b>&c\u{2028}\u{2029}\u{08}\u{0c}\n\r\t\u{01}\u{7f}\"\\é".into();
    ticket.max_spend_nrn = u64::MAX;
    ticket.max_uses = u32::MAX;
    ticket.root_epoch = u64::MAX;
    let got = String::from_utf8(canonical_resource_ticket(&ticket)).unwrap();
    let want = concat!(
        r#"{"schema":"knirv.resource_ticket.v1","ticket_id":"tkt-rust-1","#,
        r#""resource":"a\u003cb\u003e\u0026c\u2028\u2029\b\f\n\r\t\u0001"#,
        "\u{7f}",
        r#"\"\\é","action":"invoke","cortex_id":"c1","connection_id":"conn-1","#,
        r#""holder_pubkey":"02aa","audience":"gateway","max_spend_nrn":18446744073709551615,"#,
        r#""max_uses":4294967295,"root_epoch":18446744073709551615,"#,
        r#""issued_at":1800000000,"expires_at":1800000060}"#,
    );
    assert_eq!(got, want);
}

#[test]
fn round_trip_and_refusals_without_the_vector_file() {
    let key = [0x11u8; 32];
    let now = 1_800_000_000i64;
    let record = sign_resource_ticket(&key, "knirv-test-1", &sample(now, 60)).unwrap();
    let root = BASE64.decode(&record.signed.public_key).unwrap();
    let trusted = vec![root.clone()];
    verify_resource_ticket(&record, &trusted, "knirv-test-1", 0, now).unwrap();

    fn detail(
        r: &ResourceTicketRecord,
        roots: &[Vec<u8>],
        min_epoch: u64,
        at: i64,
    ) -> Result<(), ResourceTicketFailure> {
        verify_resource_ticket_detail(r, roots, "knirv-test-1", min_epoch, at)
    }
    assert_eq!(detail(&record, &[], 0, now), Err(ResourceTicketFailure::NoTrustRoot));
    assert_eq!(detail(&record, &[vec![]], 0, now), Err(ResourceTicketFailure::WrongSigner));
    assert_eq!(detail(&record, &trusted, 8, now), Err(ResourceTicketFailure::Epoch));
    assert_eq!(detail(&record, &trusted, 0, now + 60), Err(ResourceTicketFailure::Expired));
    assert_eq!(detail(&record, &trusted, 0, now - 31), Err(ResourceTicketFailure::Future));
    assert_eq!(detail(&record, &trusted, 0, now - 30), Ok(()));

    let mut edited = record.clone();
    edited.ticket.audience = "other-gateway".into();
    assert_eq!(detail(&edited, &trusted, 0, now), Err(ResourceTicketFailure::BadSignature));

    let mut unsigned = record.clone();
    unsigned.signed.signature.clear();
    assert_eq!(detail(&unsigned, &trusted, 0, now), Err(ResourceTicketFailure::Unsigned));

    // The crate-error form carries the Go error text.
    let err = verify_resource_ticket(&record, &trusted, "knirv-test-1", 8, now).unwrap_err();
    assert!(err.to_string().contains(ResourceTicketFailure::Epoch.message()), "{err}");
}

#[test]
fn issuing_refuses_a_bad_shape() {
    let now = 1_800_000_000i64;
    let key = [0x11u8; 32];
    let mut no_expiry = sample(now, 60);
    no_expiry.expires_at_unix = 0;
    let err = resource_ticket_envelope("knirv-test-1", &no_expiry).unwrap_err();
    assert!(err.to_string().contains(ResourceTicketFailure::NoExpiry.message()), "{err}");

    let err = sign_resource_ticket(&key, "knirv-test-1", &sample(now, 600)).unwrap_err();
    assert!(err.to_string().contains(ResourceTicketFailure::Lifetime.message()), "{err}");

    // The lifetime check cannot be bypassed by an overflowing window.
    let mut huge = sample(1, 60);
    huge.expires_at_unix = i64::MAX;
    let err = resource_ticket_envelope("knirv-test-1", &huge).unwrap_err();
    assert!(err.to_string().contains(ResourceTicketFailure::Lifetime.message()), "{err}");

    let exact = sample(now, MAX_RESOURCE_TICKET_LIFETIME_SECONDS);
    resource_ticket_envelope("knirv-test-1", &exact).unwrap();
    assert_eq!(
        check_resource_ticket_window(&exact, now + MAX_RESOURCE_TICKET_LIFETIME_SECONDS - 1, 0),
        Ok(())
    );
}
