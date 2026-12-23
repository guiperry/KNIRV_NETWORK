/**
 * Resource ticket v2 parity (T-5). Every case in testvectors/signing/resource_ticket_v2.json
 * must give the same result code here as in go-package/signing (TestResourceTicketV2Vectors)
 * and core/tests/resource_ticket_v2_vectors.rs. Returns the number of cases checked.
 */
export declare function runResourceTicketV2Vectors(vectors: any): Promise<number>;
/** The max_spend_nrn format contract, checked directly. */
export declare function checkMaxSpendFormat(): void;
