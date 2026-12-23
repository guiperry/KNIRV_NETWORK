// Verifies the shared delivery receipt vectors (T-235 K0) from the SDK TypeScript signing
// module. Go (go-package/signing) and Rust (core/tests/delivery_receipt_vectors.rs) read
// the same JSON and must report the same code for every case.
import { readFile } from "node:fs/promises";
import { initLocal } from "../signing.js";
import { runDeliveryReceiptVectors } from "../deliveryReceipt.test.js";

const vectors = JSON.parse(await readFile(new URL("../../testvectors/signing/delivery_receipt_v1.json", import.meta.url), "utf8"));
await initLocal();
const count = await runDeliveryReceiptVectors(vectors);
console.log(`delivery receipt vectors: ${count} cases agree with the Go and Rust verifiers`);
