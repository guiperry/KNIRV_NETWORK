/**
 * Delivery receipt parity (T-235 K0). Every case in testvectors/signing/delivery_receipt_v1.json
 * must give the same result code here as in go-package/signing (TestDeliveryReceiptVectors)
 * and the Rust core (core/tests/delivery_receipt_vectors.rs). Returns the number of cases checked.
 */
export declare function runDeliveryReceiptVectors(vectors: any): Promise<number>;
