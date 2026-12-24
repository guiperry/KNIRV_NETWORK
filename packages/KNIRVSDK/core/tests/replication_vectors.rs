// T-611 rev 2: every replication vector in testvectors/replication/ has a consuming test here.
// append_only.json and fork.json are checked through core compare(); pull_auth.json is
// checked through the PullRequest canonical encoding and its SHA-256. The signed pull accept and
// reject cases are NOT covered (open owner question: payload-only, or wait for a signer fixture).

use knirv_sdk::replication::{compare, Follow, Head, PullRequest};
use serde_json::Value;
use sha2::{Digest, Sha256};

const APPEND_ONLY: &str = include_str!("../../testvectors/replication/append_only.json");
const FORK: &str = include_str!("../../testvectors/replication/fork.json");
const PULL_AUTH: &str = include_str!("../../testvectors/replication/pull_auth.json");

fn load(raw: &str) -> Value {
    serde_json::from_str(raw).expect("replication vector parses")
}

#[test]
fn append_only_hashes_and_steps_match() {
    let v = load(APPEND_ONLY);
    let heads: Vec<Head> = serde_json::from_value(v["heads"].clone()).expect("heads");
    let hashes: Vec<String> = serde_json::from_value(v["hashes"].clone()).expect("hashes");
    assert_eq!(heads.len(), hashes.len());
    for (head, want) in heads.iter().zip(hashes.iter()) {
        assert_eq!(
            &head.hash().expect("hash"),
            want,
            "append_only hash drifted"
        );
    }
    let steps = v["steps"].as_array().expect("steps");
    assert_eq!(steps.len(), 5);
    for step in steps {
        let local_seq = step["local_seq"].as_u64().expect("local_seq");
        let next_seq = step["next_seq"].as_u64().expect("next_seq");
        let local = heads
            .iter()
            .find(|h| h.seq == local_seq)
            .expect("local head");
        let next = heads.iter().find(|h| h.seq == next_seq).expect("next head");
        let got = compare(local, next);
        match step["expect"].as_str().expect("expect") {
            "accepted" => assert_eq!(
                got.unwrap(),
                Follow::Accepted,
                "step {local_seq}->{next_seq}"
            ),
            "gap" => assert_eq!(got.unwrap(), Follow::Gap, "step {local_seq}->{next_seq}"),
            other => panic!("unknown expect {other}"),
        }
    }
}

#[test]
fn fork_cases_match_expected_results() {
    let v = load(FORK);
    let local: Head = serde_json::from_value(v["local"].clone()).expect("local head");
    assert_eq!(
        local.hash().expect("local hash"),
        v["local_hash"].as_str().expect("local_hash")
    );
    for case in v["cases"].as_array().expect("cases") {
        let name = case["name"].as_str().expect("name");
        let next: Head = serde_json::from_value(case["next"].clone()).expect("next head");
        let got = compare(&local, &next);
        match case["expect"].as_str().expect("expect") {
            "old" => assert_eq!(got.unwrap(), Follow::Old, "{name}"),
            "gap" => assert_eq!(got.unwrap(), Follow::Gap, "{name}"),
            e if e.starts_with("diverged") => {
                assert_eq!(got.unwrap_err().code, "diverged", "{name}")
            }
            other => panic!("unknown expect {other} in {name}"),
        }
    }
}

#[test]
fn pull_auth_canonical_and_digest_match() {
    let v = load(PULL_AUTH);
    assert_eq!(v["domain"].as_str(), Some("knirv.replication"));
    assert_eq!(v["purpose"].as_str(), Some("replication-pull"));
    for case in v["cases"].as_array().expect("cases") {
        let name = case["name"].as_str().expect("name");
        let request: PullRequest =
            serde_json::from_value(case["request"].clone()).expect("pull request");
        let canonical = serde_json::to_string(&request).expect("encode");
        assert_eq!(
            canonical,
            case["canonical"].as_str().expect("canonical"),
            "{name}: canonical"
        );
        let digest: String = Sha256::digest(canonical.as_bytes())
            .iter()
            .map(|b| format!("{b:02x}"))
            .collect();
        assert_eq!(
            digest,
            case["sha256"].as_str().expect("sha256"),
            "{name}: digest"
        );
    }
}
