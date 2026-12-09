// Verifies the shared resource ticket vectors (M3) from the SDK TypeScript signing
// module. Go (go-package/signing) and Rust (core/tests/resource_ticket_vectors.rs)
// read the same JSON and must report the same code for every case.
import { readFile } from "node:fs/promises";
import { initLocal } from "../signing.js";
import { runResourceTicketVectors } from "../resourceTicket.test.js";

const vectors = JSON.parse(await readFile(new URL("../../testvectors/signing/resource_ticket_v1.json", import.meta.url), "utf8"));
await initLocal();
const count = await runResourceTicketVectors(vectors);
console.log(`resource ticket vectors: ${count} cases agree with the Go and Rust verifiers`);
