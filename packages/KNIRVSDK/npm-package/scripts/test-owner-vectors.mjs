// T-1009 K3: shape check of the owner-confirmation vectors shared with Rust
// (core/tests/owner_vectors.rs) and Go (go-package/signing/owner_vector_test.go).
// Real signature verification needs the wasm core refresh (OQ-1339) and is not run here.
// Loader (OQ-1422 B): reads the vector file relative to this script via import.meta.url.
// No node:path and no cwd dependency, so the script runs from any checkout with no added deps.
import * as fs from "node:fs";

const file = new URL("../testvectors/signing/knirv_owner_v1.json", import.meta.url);
const doc = JSON.parse(fs.readFileSync(file, "utf8"));
const cases = doc.cases;
if (!Array.isArray(cases) || cases.length !== 10) {
  throw new Error(`knirv_owner_v1.json: expected 10 cases, got ${Array.isArray(cases) ? cases.length : "none"}`);
}
const accept = cases.find((c) => c.expect === "accept");
if (!accept || accept.verify_domain !== "knirv.owner" || accept.verify_purpose !== "owner-confirmation") {
  throw new Error("knirv_owner_v1.json: accept case must use knirv.owner / owner-confirmation");
}
console.log(`test-owner-vectors: ok (${cases.length} cases; real-signature check skipped: needs wasm refresh OQ-1339)`);
