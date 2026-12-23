import { canonicalDeliveryReceipt, checkDeliveryReceiptWindow, signMessageEnvelope, verifyDeliveryReceipt, verifyDeliveryReceiptDetail, DeliveryReceiptError, CHAIN_DOMAIN, PURPOSE_DELIVERY_RECEIPT, DELIVERY_RECEIPT_SCHEMA, MAX_DELIVERY_RECEIPT_AGE_SECONDS, DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS, MAX_RECEIPT_AMOUNT_DIGITS, } from './signing.js';
function fail(message) {
    throw new Error(message);
}
const fromB64 = (value) => Uint8Array.from(atob(value), (c) => c.charCodeAt(0));
const fromHex = (value) => Uint8Array.from(value.match(/../g) ?? [], (pair) => parseInt(pair, 16));
const utf8 = (bytes) => new TextDecoder().decode(bytes);
async function codeOf(testCase) {
    const verdict = await verifyDeliveryReceiptDetail(testCase.record, fromB64(testCase.expected_provider_base64), testCase.chain_id, new Date(testCase.now_unix * 1000));
    return verdict.valid ? 'ok' : verdict.code;
}
/**
 * Delivery receipt parity (T-235 K0). Every case in testvectors/signing/delivery_receipt_v1.json
 * must give the same result code here as in go-package/signing (TestDeliveryReceiptVectors)
 * and the Rust core (core/tests/delivery_receipt_vectors.rs). Returns the number of cases checked.
 */
export async function runDeliveryReceiptVectors(vectors) {
    if (vectors.schema_version !== 'knirv.testvector.delivery_receipt.v1')
        fail(`schema_version = ${vectors.schema_version}`);
    if (vectors.domain !== CHAIN_DOMAIN)
        fail(`domain = ${vectors.domain}`);
    if (vectors.purpose !== PURPOSE_DELIVERY_RECEIPT)
        fail(`purpose = ${vectors.purpose}`);
    if (vectors.receipt_schema !== DELIVERY_RECEIPT_SCHEMA)
        fail(`receipt_schema = ${vectors.receipt_schema}`);
    if (vectors.max_age_seconds !== MAX_DELIVERY_RECEIPT_AGE_SECONDS)
        fail('max_age_seconds differs');
    if (vectors.clock_skew_seconds !== DELIVERY_RECEIPT_CLOCK_SKEW_SECONDS)
        fail('clock_skew_seconds differs');
    if (vectors.max_amount_digits !== MAX_RECEIPT_AMOUNT_DIGITS)
        fail('max_amount_digits differs');
    const cases = vectors.cases;
    if (!Array.isArray(cases) || cases.length < 20)
        fail(`expected the full case list, got ${cases?.length}`);
    // 1. Every case reports its code.
    const mismatches = [];
    for (const testCase of cases) {
        const got = await codeOf(testCase);
        if (got !== testCase.expect)
            mismatches.push(`${testCase.name}: got ${got}, want ${testCase.expect}`);
    }
    if (mismatches.length > 0)
        fail(`delivery receipt vector mismatches:\n${mismatches.join('\n')}`);
    // 2. The cases K1 depends on, pinned by name.
    const find = (name) => cases.find((c) => c.name === name) ?? fail(`vector case ${name} is missing`);
    const pinned = {
        valid: 'ok', valid_amount_78_digits: 'ok', expired: 'receipt_expired', future_delivery: 'receipt_future',
        tampered_amount: 'receipt_bad_signature', wrong_expected_provider: 'receipt_wrong_provider',
        provider_field_not_signer: 'receipt_wrong_provider', no_expected_provider: 'receipt_no_provider',
        amount_leading_zero: 'receipt_amount', amount_79_digits: 'receipt_amount', high_s_signature: 'receipt_bad_signature',
    };
    for (const [name, want] of Object.entries(pinned)) {
        const got = await codeOf(find(name));
        if (got !== want)
            fail(`${name}: got ${got}, want ${want}`);
    }
    // 3. Canonical bytes equal the Go form, and signing them with the vector's test key
    //    reproduces the transported record (signing is deterministic).
    const providerKey = fromHex(vectors.provider_private_key_hex);
    let signable = 0;
    for (const testCase of cases) {
        if (typeof testCase.canonical_base64 !== 'string')
            continue;
        const receipt = testCase.record.receipt;
        const canonical = canonicalDeliveryReceipt(receipt);
        const want = fromB64(testCase.canonical_base64);
        if (utf8(canonical) !== utf8(want))
            fail(`${testCase.name}: canonical bytes differ from the Go form:\n got  ${utf8(canonical)}\n want ${utf8(want)}`);
        const signed = await signMessageEnvelope(providerKey, {
            domain: CHAIN_DOMAIN, purpose: PURPOSE_DELIVERY_RECEIPT, chainId: testCase.chain_id, nonce: receipt.receipt_id,
            issuedAtUnix: receipt.delivered_at, expiresAtUnix: BigInt(receipt.delivered_at) + BigInt(MAX_DELIVERY_RECEIPT_AGE_SECONDS),
            payload: canonical,
        });
        for (const field of ['envelope', 'signature', 'public_key', 'address']) {
            if (signed[field] !== testCase.record.signed[field])
                fail(`${testCase.name}: signed.${field} differs from the vector`);
        }
        if (signed.public_key !== vectors.provider_public_key_base64)
            fail('provider public key differs from the vector');
        signable++;
    }
    if (signable < 4)
        fail(`expected at least four signable cases, got ${signable}`);
    // 4. The amount stays a string in the canonical form.
    const base = find('valid').record.receipt;
    const wide = utf8(canonicalDeliveryReceipt({ ...base, amount_base_units: '18446744073709551616' }));
    if (!wide.includes('"amount_base_units":"18446744073709551616","delivered_at":'))
        fail(`wide amount canonical form: ${wide}`);
    const throws = (fn, pattern, what) => {
        try {
            fn();
        }
        catch (error) {
            if (pattern.test(error.message))
                return;
            fail(`${what}: unexpected error ${error.message}`);
        }
        fail(`${what}: did not throw`);
    };
    throws(() => canonicalDeliveryReceipt({ ...base, delivered_at: 2 ** 60 }), /not an exact integer/, 'inexact delivered_at');
    throws(() => canonicalDeliveryReceipt({ ...base, action: 7 }), /not a string/, 'numeric action');
    // 5. The throwing form carries the same code, and the window helper agrees.
    const valid = find('valid');
    const provider = fromB64(valid.expected_provider_base64);
    const now = new Date(valid.now_unix * 1000);
    await verifyDeliveryReceipt(valid.record, provider, valid.chain_id, now);
    let thrown;
    try {
        await verifyDeliveryReceipt(valid.record, new Uint8Array(0), valid.chain_id, now);
    }
    catch (error) {
        thrown = error;
    }
    if (!(thrown instanceof DeliveryReceiptError) || thrown.code !== 'receipt_no_provider')
        fail(`throwing form: ${String(thrown)}`);
    checkDeliveryReceiptWindow(base, now);
    throws(() => checkDeliveryReceiptWindow(base, new Date((Number(base.delivered_at) + MAX_DELIVERY_RECEIPT_AGE_SECONDS) * 1000)), /older than the maximum age/, 'window at max age');
    return cases.length;
}
