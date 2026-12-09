//! Evidence bundle event kinds (DVE-U12; `DVE_Connection.md` D6 step 2 and D7 step 4).
//!
//! The Rust core owns these kinds: the payload schema, its canonical encoding and
//! its validation (owner decision O-DVE-15). The Go `dveevidence` package and the
//! TypeScript binding only call the operations in `bindings/ops.rs`.
//!
//! The hash chain in `eventlog` covers each event's index, timestamp, type, payload
//! and previous hash. The payload of `validation_result` and `error_staged` is a
//! typed struct, and its canonical form is its fields in declaration order:
//!
//! - [`build_checked`] validates each typed payload and stores its canonical form,
//!   so the key order a caller writes does not change the hash.
//! - [`verify_checked`] refuses a chain whose typed payload is malformed or is not
//!   in canonical form, even when its hashes are intact.
//!
//! `decision`, `error` and any legacy event type keep untyped payloads.

use serde::{de::DeserializeOwned, Deserialize, Serialize};
use serde_json::{json, Value};

use super::eventlog;

pub const DECISION: &str = "decision";
pub const ERROR: &str = "error";
pub const VALIDATION_RESULT: &str = "validation_result";
pub const ERROR_STAGED: &str = "error_staged";
pub const REPRODUCER_TRACE: &str = "reproducer_trace";
pub const FAILING_TEST_DELTA: &str = "failing_test_delta";
pub const LEASE_ISSUED: &str = "lease_issued";
pub const LEASE_EXTENDED: &str = "lease_extended";
pub const LEASE_EXPIRED: &str = "lease_expired";
pub const LEASE_RELEASED: &str = "lease_released";

/// Every event kind the evidence bundle names.
pub const KINDS: [&str; 10] = [
    DECISION,
    ERROR,
    VALIDATION_RESULT,
    ERROR_STAGED,
    REPRODUCER_TRACE,
    FAILING_TEST_DELTA,
    LEASE_ISSUED,
    LEASE_EXTENDED,
    LEASE_EXPIRED,
    LEASE_RELEASED,
];

/// A sealed ErrorTestSuite holds exactly this many brackets (plan D5).
pub const SUITE_SIZE: usize = 8;

/// The DVE staging state machine (plan D7 step 3). A closed set: a new stage is a
/// schema change and needs its own vectors.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Stage {
    Staged,
    Submitted,
    Promoted,
    Rejected,
    Discarded,
}

/// The reproducer verdict (plan D6 step 3). Every `validation_result` has one.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Verdict {
    Validated,
    Rejected,
    Inconclusive,
}

/// Payload of an `error_staged` event. `error_node_id` is required once `stage` is
/// `promoted`, and optional before that.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ErrorStaged {
    pub dve_id: String,
    pub error_signature: String,
    pub stage: Stage,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub error_node_id: Option<String>,
}

/// One bracket's outcome in a `validation_result`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct NrvOutcome {
    pub nrv_id: String,
    pub passed: bool,
    pub exec_hash: String,
}

/// The sandbox a candidate ran in. `attested` is true only with a real TEE attestation.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Sandbox {
    pub runtime: String,
    pub security_level: String,
    pub attested: bool,
}

/// Payload of a `validation_result` event. `verdict` is required: a result without
/// one is not evidence.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ValidationResult {
    pub error_node_id: String,
    pub suite_hash: String,
    pub nrv_ids: Vec<String>,
    pub candidate_hash: String,
    pub per_nrv: Vec<NrvOutcome>,
    pub sandbox: Sandbox,
    pub verdict: Verdict,
}

/// A sandbox replay captured by the Proctor's `run_reproducer` action (DVE_Connection.md §4, B3).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ReproducerTrace {
    pub error_node_id: String,
    pub run_id: String,
    pub agent_id: String,
    pub sandbox: Sandbox,
    pub replay_steps: Vec<ReplayStep>,
    pub captured_at: String,
}

/// One recorded step of a reproducer replay.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ReplayStep {
    pub index: u32,
    pub action: String,
    pub input_hash: String,
    pub output_hash: String,
}

/// The bracket/regression delta attached on failure feedback (DVE_Connection.md D6 step 5).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct FailingTestDelta {
    pub error_node_id: String,
    pub nrv_id: String,
    pub before: Bracket,
    pub after: Bracket,
}

/// One bracket's before/after outcome in a `failing_test_delta`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Bracket {
    pub bracket_id: String,
    pub passed: bool,
    pub exec_hash: String,
}

/// Whether `kind` is one of the evidence bundle's named kinds.
pub fn is_known(kind: &str) -> bool {
    KINDS.contains(&kind)
}

/// Whether `kind` has a typed payload (and so a canonical form).
pub fn is_typed(kind: &str) -> bool {
    matches!(kind, VALIDATION_RESULT | ERROR_STAGED | REPRODUCER_TRACE | FAILING_TEST_DELTA)
}

/// Checks a payload of `kind`, in any key order. Untyped kinds pass. A kind the
/// evidence bundle does not name is refused.
pub fn check_event(kind: &str, payload: Option<&Value>) -> Result<(), String> {
    if !is_known(kind) {
        return Err(format!("unknown event kind {kind}"));
    }
    if !is_typed(kind) {
        return Ok(());
    }
    let payload = present(payload)?;
    canonical_payload(kind, payload).map(|_| ())
}

/// The canonical form of a typed payload: its fields in declaration order, after
/// the schema and semantic checks. `Ok(None)` for an untyped kind.
pub fn canonical_payload(kind: &str, payload: &Value) -> Result<Option<Value>, String> {
    let value = match kind {
        VALIDATION_RESULT => {
            let result: ValidationResult = typed(payload)?;
            check_validation_result(&result)?;
            to_value(&result)?
        }
        ERROR_STAGED => {
            let staged: ErrorStaged = typed(payload)?;
            check_error_staged(&staged)?;
            to_value(&staged)?
        }
        REPRODUCER_TRACE => {
            let trace: ReproducerTrace = typed(payload)?;
            check_reproducer_trace(&trace)?;
            to_value(&trace)?
        }
        FAILING_TEST_DELTA => {
            let delta: FailingTestDelta = typed(payload)?;
            check_failing_test_delta(&delta)?;
            to_value(&delta)?
        }
        _ => return Ok(None),
    };
    Ok(Some(value))
}

/// The first event whose typed payload is malformed or not canonical, as
/// `(index, message)`. Untyped events are not judged.
pub fn first_violation(events: &[Value]) -> Option<(usize, String)> {
    events.iter().enumerate().find_map(|(index, event)| {
        let kind = event_type(event);
        if !is_typed(kind) {
            return None;
        }
        verify_typed(kind, event.get("payload"))
            .err()
            .map(|message| (index, format!("{kind}: {message}")))
    })
}

/// [`eventlog::build_chain`] over canonical typed payloads. A malformed typed payload
/// is refused before it is hashed.
pub fn build_checked(events: &[Value]) -> Result<(Vec<Value>, String), String> {
    let mut canonical = Vec::with_capacity(events.len());
    for (index, event) in events.iter().enumerate() {
        let kind = event_type(event);
        let mut event = event.clone();
        if is_typed(kind) {
            let form = present(event.get("payload"))
                .and_then(|payload| canonical_payload(kind, payload))
                .map_err(|message| format!("event {index} {kind}: {message}"))?;
            if let (Some(object), Some(form)) = (event.as_object_mut(), form) {
                object.insert("payload".into(), form);
            }
        }
        canonical.push(event);
    }
    eventlog::build_chain(&canonical)
}

/// [`eventlog::verify_json`] that also refuses a chain whose typed payload is
/// malformed or not canonical, even when its hashes are intact. The result has the
/// same shape as the chain's own verdict.
pub fn verify_checked(events_json: &str, expected_root: &str) -> String {
    if let Ok(events) = serde_json::from_str::<Vec<Value>>(events_json) {
        if let Some((index, message)) = first_violation(&events) {
            return json!({ "valid": false, "tip": "", "failing_index": index, "error": message })
                .to_string();
        }
    }
    eventlog::verify_json(events_json, expected_root)
}

fn event_type(event: &Value) -> &str {
    event.get("type").and_then(Value::as_str).unwrap_or_default()
}

fn present(payload: Option<&Value>) -> Result<&Value, String> {
    payload
        .filter(|payload| !payload.is_null())
        .ok_or_else(|| "payload must be an object".to_owned())
}

/// A typed payload must be in canonical form on verify: same content, same bytes.
fn verify_typed(kind: &str, payload: Option<&Value>) -> Result<(), String> {
    let payload = present(payload)?;
    let form = canonical_payload(kind, payload)?.unwrap_or(Value::Null);
    if to_text(&form) != to_text(payload) {
        return Err("payload is not in canonical form".to_owned());
    }
    Ok(())
}

fn typed<T: DeserializeOwned>(payload: &Value) -> Result<T, String> {
    if !payload.is_object() {
        return Err("payload must be an object".to_owned());
    }
    serde_json::from_value(payload.clone()).map_err(|error| error.to_string())
}

fn to_value<T: Serialize>(value: &T) -> Result<Value, String> {
    serde_json::to_value(value).map_err(|error| error.to_string())
}

fn to_text(value: &Value) -> String {
    serde_json::to_string(value).unwrap_or_default()
}

fn non_empty(name: &str, value: &str) -> Result<(), String> {
    if value.trim().is_empty() {
        return Err(format!("{name} must be a non-empty string"));
    }
    Ok(())
}

fn check_validation_result(result: &ValidationResult) -> Result<(), String> {
    non_empty("error_node_id", &result.error_node_id)?;
    non_empty("suite_hash", &result.suite_hash)?;
    non_empty("candidate_hash", &result.candidate_hash)?;
    if result.nrv_ids.len() != SUITE_SIZE {
        return Err(format!("nrv_ids must hold {SUITE_SIZE} entries"));
    }
    for id in &result.nrv_ids {
        non_empty("nrv_ids entry", id)?;
    }
    if result.per_nrv.len() != SUITE_SIZE {
        return Err(format!("per_nrv must hold {SUITE_SIZE} entries"));
    }
    for (index, entry) in result.per_nrv.iter().enumerate() {
        non_empty("per_nrv nrv_id", &entry.nrv_id)?;
        if entry.nrv_id != result.nrv_ids[index] {
            return Err(format!("per_nrv[{index}].nrv_id does not match nrv_ids[{index}]"));
        }
        non_empty("per_nrv exec_hash", &entry.exec_hash)?;
    }
    non_empty("sandbox runtime", &result.sandbox.runtime)?;
    non_empty("sandbox security_level", &result.sandbox.security_level)?;
    Ok(())
}

fn check_error_staged(staged: &ErrorStaged) -> Result<(), String> {
    non_empty("dve_id", &staged.dve_id)?;
    non_empty("error_signature", &staged.error_signature)?;
    match (&staged.error_node_id, staged.stage) {
        (Some(id), _) => non_empty("error_node_id", id)?,
        (None, Stage::Promoted) => return Err("a promoted stage requires error_node_id".to_owned()),
        (None, _) => {}
    }
    Ok(())
}

fn check_reproducer_trace(trace: &ReproducerTrace) -> Result<(), String> {
    non_empty("error_node_id", &trace.error_node_id)?;
    non_empty("run_id", &trace.run_id)?;
    non_empty("agent_id", &trace.agent_id)?;
    if trace.replay_steps.is_empty() {
        return Err("replay_steps must hold at least one step".to_owned());
    }
    non_empty("sandbox runtime", &trace.sandbox.runtime)?;
    non_empty("sandbox security_level", &trace.sandbox.security_level)?;
    for step in &trace.replay_steps {
        non_empty("replay_steps action", &step.action)?;
        non_empty("replay_steps input_hash", &step.input_hash)?;
        non_empty("replay_steps output_hash", &step.output_hash)?;
    }
    non_empty("captured_at", &trace.captured_at)?;
    Ok(())
}

fn check_failing_test_delta(delta: &FailingTestDelta) -> Result<(), String> {
    non_empty("error_node_id", &delta.error_node_id)?;
    non_empty("nrv_id", &delta.nrv_id)?;
    non_empty("before bracket_id", &delta.before.bracket_id)?;
    non_empty("before exec_hash", &delta.before.exec_hash)?;
    non_empty("after bracket_id", &delta.after.bracket_id)?;
    non_empty("after exec_hash", &delta.after.exec_hash)?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn fixture() -> Value {
        let path = format!("{}/../testvectors/evidence/event_kinds_v1.json", env!("CARGO_MANIFEST_DIR"));
        serde_json::from_slice(&std::fs::read(path).unwrap()).unwrap()
    }

    fn events_of(value: &Value) -> Vec<Value> {
        value.as_array().unwrap().clone()
    }

    fn valid_result() -> Value {
        let nrv_ids: Vec<String> = (0..SUITE_SIZE).map(|i| format!("nrv-{i}")).collect();
        let per_nrv: Vec<Value> = nrv_ids
            .iter()
            .map(|id| json!({"nrv_id": id, "passed": true, "exec_hash": format!("sha256:{id}")}))
            .collect();
        json!({
            "error_node_id": "en-1", "suite_hash": "sha256:5b2c", "nrv_ids": nrv_ids,
            "candidate_hash": "sha256:c4d1", "per_nrv": per_nrv,
            "sandbox": {"runtime": "docker", "security_level": "standard", "attested": false},
            "verdict": "validated"
        })
    }

    /// The shared vector: the build reproduces the pinned events and root byte for
    /// byte (from a payload written in a different key order), the pinned chain
    /// verifies, and every tamper, non-canonical chain and schema case is refused.
    #[test]
    fn event_kinds_match_the_shared_vectors() {
        let fx = fixture();
        let root = fx["root"].as_str().unwrap();

        let (built, built_root) = build_checked(&events_of(&fx["input"])).unwrap();
        assert_eq!(built_root, root);
        assert_eq!(Value::Array(built).to_string(), fx["events"].to_string());

        let verdict: Value = serde_json::from_str(&verify_checked(&fx["events"].to_string(), root)).unwrap();
        assert_eq!(verdict["valid"], true, "{verdict}");

        for case in fx["tampers"].as_array().unwrap() {
            let name = case["name"].as_str().unwrap();
            let verdict: Value = serde_json::from_str(&verify_checked(&case["events"].to_string(), root)).unwrap();
            assert_eq!(verdict["valid"], false, "tamper {name} was accepted");
        }

        for case in fx["non_canonical"].as_array().unwrap() {
            let name = case["name"].as_str().unwrap();
            let verdict: Value = serde_json::from_str(&verify_checked(&case["events"].to_string(), case["root"].as_str().unwrap())).unwrap();
            assert_eq!(verdict["valid"], false, "non-canonical {name} was accepted");
            assert!(verdict["error"].as_str().unwrap().contains("canonical"), "{name}: {verdict}");
        }

        for case in fx["schema_invalid"].as_array().unwrap() {
            let name = case["name"].as_str().unwrap();
            let verdict: Value = serde_json::from_str(&verify_checked(&case["events"].to_string(), case["root"].as_str().unwrap())).unwrap();
            assert_eq!(verdict["valid"], false, "schema case {name} was accepted");
            assert!(verdict["error"].as_str().unwrap().contains(case["expect"].as_str().unwrap()), "{name}: {verdict}");
            assert!(build_checked(&events_of(&case["input"])).is_err(), "schema case {name} was built");
        }
    }

    #[test]
    fn a_result_without_a_verdict_is_refused() {
        let mut payload = valid_result();
        payload.as_object_mut().unwrap().remove("verdict");
        let error = check_event(VALIDATION_RESULT, Some(&payload)).unwrap_err();
        assert!(error.contains("verdict"), "{error}");
    }

    #[test]
    fn a_verdict_outside_the_set_is_refused() {
        let mut payload = valid_result();
        payload["verdict"] = json!("maybe");
        assert!(check_event(VALIDATION_RESULT, Some(&payload)).unwrap_err().contains("maybe"));
    }

    #[test]
    fn every_verdict_in_the_set_is_accepted() {
        for verdict in ["validated", "rejected", "inconclusive"] {
            let mut payload = valid_result();
            payload["verdict"] = json!(verdict);
            assert!(check_event(VALIDATION_RESULT, Some(&payload)).is_ok(), "{verdict}");
        }
    }

    #[test]
    fn a_suite_must_hold_eight_brackets_in_order() {
        let mut short = valid_result();
        short["nrv_ids"].as_array_mut().unwrap().pop();
        assert!(check_event(VALIDATION_RESULT, Some(&short)).is_err());

        let mut swapped = valid_result();
        swapped["per_nrv"][2]["nrv_id"] = json!("nrv-9");
        assert!(check_event(VALIDATION_RESULT, Some(&swapped)).unwrap_err().contains("per_nrv[2]"));
    }

    #[test]
    fn a_promoted_stage_needs_an_error_node() {
        let base = json!({"dve_id": "dve-a", "error_signature": "sha256:aa", "stage": "promoted"});
        assert!(check_event(ERROR_STAGED, Some(&base)).unwrap_err().contains("error_node_id"));
        let with_node = json!({"dve_id": "dve-a", "error_signature": "sha256:aa", "stage": "promoted", "error_node_id": "en-1"});
        assert!(check_event(ERROR_STAGED, Some(&with_node)).is_ok());
    }

    #[test]
    fn the_stage_set_is_exactly_five_names() {
        for stage in ["staged", "submitted", "promoted", "rejected", "discarded"] {
            let mut payload = json!({"dve_id": "dve-a", "error_signature": "sha256:aa", "stage": stage, "error_node_id": "en-1"});
            assert!(check_event(ERROR_STAGED, Some(&payload)).is_ok(), "{stage}");
            payload["stage"] = json!("archived");
            assert!(check_event(ERROR_STAGED, Some(&payload)).unwrap_err().contains("archived"));
        }
    }

    #[test]
    fn an_optional_node_id_may_be_absent_before_promotion() {
        let staged = json!({"dve_id": "dve-a", "error_signature": "sha256:aa", "stage": "staged"});
        assert!(check_event(ERROR_STAGED, Some(&staged)).is_ok());
    }

    #[test]
    fn unknown_fields_are_refused() {
        let mut payload = json!({"dve_id": "dve-a", "error_signature": "sha256:aa", "stage": "staged"});
        payload["extra"] = json!(1);
        assert!(check_event(ERROR_STAGED, Some(&payload)).is_err());
    }

    #[test]
    fn other_kinds_keep_untyped_payloads() {
        assert!(check_event(DECISION, None).is_ok());
        assert!(check_event(ERROR, Some(&json!("anything"))).is_ok());
    }

    #[test]
    fn an_unnamed_kind_is_refused_by_the_check() {
        assert!(check_event("start", None).unwrap_err().contains("unknown event kind"));
        assert!(!is_known("validation"));
        assert!(!is_known(""));
    }

    #[test]
    fn is_known_names_exactly_the_ten_kinds() {
        assert_eq!(KINDS.len(), 10);
        for kind in KINDS {
            assert!(is_known(kind));
        }
    }

    fn valid_reproducer_trace() -> Value {
        json!({
            "error_node_id": "en-1",
            "run_id": "run-1",
            "agent_id": "agent-1",
            "sandbox": {"runtime": "docker", "security_level": "standard", "attested": false},
            "replay_steps": [
                {"index": 0, "action": "read_artifact", "input_hash": "sha256:in0", "output_hash": "sha256:out0"},
                {"index": 1, "action": "run_reproducer", "input_hash": "sha256:in1", "output_hash": "sha256:out1"}
            ],
            "captured_at": "2026-11-17T10:00:00Z"
        })
    }

    fn valid_failing_test_delta() -> Value {
        json!({
            "error_node_id": "en-1",
            "nrv_id": "nrv-0",
            "before": {"bracket_id": "br-0", "passed": true, "exec_hash": "sha256:bb"},
            "after": {"bracket_id": "br-0", "passed": false, "exec_hash": "sha256:aa"}
        })
    }

    #[test]
    fn reproducer_trace_round_trips_canonical_form() {
        let canonical = canonical_payload(REPRODUCER_TRACE, &valid_reproducer_trace()).unwrap().unwrap();
        let permuted = json!({
            "captured_at": "2026-11-17T10:00:00Z",
            "run_id": "run-1",
            "agent_id": "agent-1",
            "sandbox": {"security_level": "standard", "runtime": "docker", "attested": false},
            "error_node_id": "en-1",
            "replay_steps": [
                {"index": 0, "action": "read_artifact", "output_hash": "sha256:out0", "input_hash": "sha256:in0"},
                {"index": 1, "action": "run_reproducer", "output_hash": "sha256:out1", "input_hash": "sha256:in1"}
            ]
        });
        let permuted_canonical = canonical_payload(REPRODUCER_TRACE, &permuted).unwrap().unwrap();
        assert_eq!(to_text(&canonical), to_text(&permuted_canonical));
    }

    #[test]
    fn failing_test_delta_round_trips_canonical_form() {
        let canonical = canonical_payload(FAILING_TEST_DELTA, &valid_failing_test_delta()).unwrap().unwrap();
        let permuted = json!({
            "nrv_id": "nrv-0",
            "error_node_id": "en-1",
            "after": {"exec_hash": "sha256:aa", "bracket_id": "br-0", "passed": false},
            "before": {"exec_hash": "sha256:bb", "bracket_id": "br-0", "passed": true}
        });
        let permuted_canonical = canonical_payload(FAILING_TEST_DELTA, &permuted).unwrap().unwrap();
        assert_eq!(to_text(&canonical), to_text(&permuted_canonical));
    }

    #[test]
    fn reproducer_trace_refuses_unknown_fields() {
        let mut payload = valid_reproducer_trace();
        payload["extra"] = json!(1);
        assert!(check_event(REPRODUCER_TRACE, Some(&payload)).is_err());
    }

    #[test]
    fn failing_test_delta_refuses_unknown_fields() {
        let mut payload = valid_failing_test_delta();
        payload["extra"] = json!(1);
        assert!(check_event(FAILING_TEST_DELTA, Some(&payload)).is_err());
    }

    #[test]
    fn reproducer_trace_requires_non_empty_steps() {
        let mut payload = valid_reproducer_trace();
        payload["replay_steps"] = json!([]);
        assert!(check_event(REPRODUCER_TRACE, Some(&payload)).unwrap_err().contains("replay_steps"));
    }

    #[test]
    fn failing_test_delta_requires_before_and_after() {
        let mut missing_after = valid_failing_test_delta();
        missing_after.as_object_mut().unwrap().remove("after");
        assert!(check_event(FAILING_TEST_DELTA, Some(&missing_after)).is_err());
        let mut missing_before = valid_failing_test_delta();
        missing_before.as_object_mut().unwrap().remove("before");
        assert!(check_event(FAILING_TEST_DELTA, Some(&missing_before)).is_err());
    }

    #[test]
    fn new_kinds_are_typed() {
        assert!(is_typed(REPRODUCER_TRACE));
        assert!(is_typed(FAILING_TEST_DELTA));
        assert!(check_event(REPRODUCER_TRACE, Some(&valid_reproducer_trace())).is_ok());
        assert!(check_event(FAILING_TEST_DELTA, Some(&valid_failing_test_delta())).is_ok());
    }
}
