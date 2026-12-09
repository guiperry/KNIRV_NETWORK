/**
 * Resource ticket parity (M3). Every case in testvectors/signing/resource_ticket_v1.json
 * must give the same result code here as in go-package/signing
 * (TestResourceTicketVectors) and the Rust core (core/tests/resource_ticket_vectors.rs).
 * Returns the number of cases checked.
 */
export declare function runResourceTicketVectors(vectors: any): Promise<number>;
