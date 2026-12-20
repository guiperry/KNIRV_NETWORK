// Resource ticket v2 parity (T-5, OQ-28 A). Every case in
// testvectors/signing/resource_ticket_v2.json must give the same result code here as in
// go-package/signing (TestResourceTicketV2Vectors) and in the TypeScript package
// (npm-package/src/resourceTicketV2.test.ts).
//
// Synthetic fixtures only: the root key in the vector file is a test key.

use base64::{engine::general_purpose::STANDARD as BASE64, Engine};
use knirv_sdk::signing::{
    canonical_resource_ticket_v2, valid_max_spend_nrn, verify_resource_ticket_v2_detail,
    ResourceTicketFailure, ResourceTicketRecordV2, CHAIN_DOMAIN, MAX_RESOURCE_TICKET_LIFETIME_SECONDS,
    PURPOSE_RESOURCE_TICKET, RESOURCE_TICKET_CLOCK_SKEW_SECONDS, RESOURCE_TICKET_MAX_SPEND_DIGITS,
    RESOURCE_TICKET_SCHEMA_V2,
};
use serde_json::Value;

const VECTORS: &str = include_str!("../../testvectors/signing/resource_ticket_v2.json");

fn vectors() -> Value {
    serde_json::from_str(VECTORS).expect("resource_ticket_v2.json parses")
}

fn text<'a>(value: &'a Value, key: &str) -> &'a str {
    value[key].as_str().unwrap_or_else(|| panic!("{key} is not a string"))
}

fn record(case: &Value) -> ResourceTicketRecordV2 {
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

fn code_of(case: &Value) -> &'static str {
    match verify_resource_ticket_v2_detail(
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
    assert_eq!(text(&file, "schema_version"), "knirv.testvector.resource_ticket.v2");
    assert_eq!(text(&file, "domain"), CHAIN_DOMAIN);
    assert_eq!(text(&file, "purpose"), PURPOSE_RESOURCE_TICKET);
    assert_eq!(text(&file, "ticket_schema"), RESOURCE_TICKET_SCHEMA_V2);
    assert_eq!(file["max_lifetime_seconds"].as_i64(), Some(MAX_RESOURCE_TICKET_LIFETIME_SECONDS));
    assert_eq!(file["clock_skew_seconds"].as_i64(), Some(RESOURCE_TICKET_CLOCK_SKEW_SECONDS));
    assert_eq!(file["max_spend_digits"].as_u64(), Some(RESOURCE_TICKET_MAX_SPEND_DIGITS as u64));
}

#[test]
fn every_vector_case_reports_its_code() {
    let file = vectors();
    let cases = file["cases"].as_array().expect("cases");
    assert!(cases.len() >= 25, "expected the full case list, got {}", cases.len());
    let mut failures = Vec::new();
    for case in cases {
        let got = code_of(case);
        let want = text(case, "expect");
        if got != want {
            failures.push(format!("{}: got {got}, want {want}", text(case, "name")));
        }
    }
    assert!(failures.is_empty(), "resource ticket v2 vector mismatches:\n{}", failures.join("\n"));
}

#[test]
fn canonical_bytes_match_the_go_form() {
    let file = vectors();
    let mut checked = 0;
    for case in file["cases"].as_array().expect("cases") {
        let Some(want) = case["canonical_base64"].as_str() else { continue };
        let want = BASE64.decode(want).expect("canonical_base64");
        let got = canonical_resource_ticket_v2(&record(case).ticket);
        assert_eq!(
            String::from_utf8_lossy(&got),
            String::from_utf8_lossy(&want),
            "case {}: canonical bytes differ from Go",
            text(case, "name")
        );
        checked += 1;
    }
    assert!(checked >= 2, "expected the valid cases to carry canonical bytes");
}

#[test]
fn max_spend_format_matches_the_contract() {
    assert!(valid_max_spend_nrn("1"));
    assert!(valid_max_spend_nrn("18446744073709551616"));
    assert!(valid_max_spend_nrn("99999999999999999999"));
    for bad in ["", "0", "0100", "123456789012345678901", "1e3", "-5", "1.5", " 1"] {
        assert!(!valid_max_spend_nrn(bad), "{bad:?} must be refused");
    }
    assert_eq!(RESOURCE_TICKET_MAX_SPEND_DIGITS, 20);
    assert_eq!(ResourceTicketFailure::MaxSpend.code(), "ticket_max_spend");
}
