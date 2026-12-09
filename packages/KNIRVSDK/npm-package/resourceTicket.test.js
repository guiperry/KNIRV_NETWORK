import { canonicalResourceTicket, checkResourceTicketWindow, signMessageEnvelope, verifyResourceTicket, verifyResourceTicketDetail, ResourceTicketError, CHAIN_DOMAIN, PURPOSE_RESOURCE_TICKET, RESOURCE_TICKET_SCHEMA, MAX_RESOURCE_TICKET_LIFETIME_SECONDS, RESOURCE_TICKET_CLOCK_SKEW_SECONDS, } from './signing.js';
function fail(message) {
    throw new Error(message);
}
const fromB64 = (value) => Uint8Array.from(atob(value), (c) => c.charCodeAt(0));
const fromHex = (value) => Uint8Array.from(value.match(/../g) ?? [], (pair) => parseInt(pair, 16));
const utf8 = (bytes) => new TextDecoder().decode(bytes);
async function codeOf(testCase) {
    const verdict = await verifyResourceTicketDetail(testCase.record, testCase.trusted_roots_base64.map(fromB64), testCase.chain_id, testCase.min_epoch, new Date(testCase.now_unix * 1000));
    return verdict.valid ? 'ok' : verdict.code;
}
/**
 * Resource ticket parity (M3). Every case in testvectors/signing/resource_ticket_v1.json
 * must give the same result code here as in go-package/signing
 * (TestResourceTicketVectors) and the Rust core (core/tests/resource_ticket_vectors.rs).
 * Returns the number of cases checked.
 */
export async function runResourceTicketVectors(vectors) {
    if (vectors.schema_version !== 'knirv.testvector.resource_ticket.v1')
        fail(`schema_version = ${vectors.schema_version}`);
    if (vectors.domain !== CHAIN_DOMAIN)
        fail(`domain = ${vectors.domain}`);
    if (vectors.purpose !== PURPOSE_RESOURCE_TICKET)
        fail(`purpose = ${vectors.purpose}`);
    if (vectors.ticket_schema !== RESOURCE_TICKET_SCHEMA)
        fail(`ticket_schema = ${vectors.ticket_schema}`);
    if (vectors.max_lifetime_seconds !== MAX_RESOURCE_TICKET_LIFETIME_SECONDS)
        fail('max_lifetime_seconds differs');
    if (vectors.clock_skew_seconds !== RESOURCE_TICKET_CLOCK_SKEW_SECONDS)
        fail('clock_skew_seconds differs');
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
        fail(`resource ticket vector mismatches:\n${mismatches.join('\n')}`);
    // 2. The refusals the M3 acceptance names, pinned by name.
    const find = (name) => cases.find((c) => c.name === name) ?? fail(`vector case ${name} is missing`);
    const pinned = {
        valid: 'ok', expired: 'ticket_expired', wrong_audience: 'ticket_bad_signature',
        untrusted_root: 'ticket_wrong_signer', old_epoch: 'ticket_epoch',
    };
    for (const [name, want] of Object.entries(pinned)) {
        const got = await codeOf(find(name));
        if (got !== want)
            fail(`${name}: got ${got}, want ${want}`);
    }
    // 3. Canonical bytes equal the Go form, and signing them with the vector's test key
    //    reproduces the transported record (signing is deterministic).
    const rootKey = fromHex(vectors.root_private_key_hex);
    let signable = 0;
    for (const testCase of cases) {
        if (typeof testCase.canonical_base64 !== 'string')
            continue;
        const ticket = testCase.record.ticket;
        const canonical = canonicalResourceTicket(ticket);
        const want = fromB64(testCase.canonical_base64);
        if (utf8(canonical) !== utf8(want))
            fail(`${testCase.name}: canonical bytes differ from the Go form:\n got  ${utf8(canonical)}\n want ${utf8(want)}`);
        const signed = await signMessageEnvelope(rootKey, {
            domain: CHAIN_DOMAIN, purpose: PURPOSE_RESOURCE_TICKET, chainId: testCase.chain_id, nonce: ticket.ticket_id,
            issuedAtUnix: ticket.issued_at, expiresAtUnix: ticket.expires_at, payload: canonical,
        });
        for (const field of ['envelope', 'signature', 'public_key', 'address']) {
            if (signed[field] !== testCase.record.signed[field])
                fail(`${testCase.name}: signed.${field} differs from the vector`);
        }
        if (signed.public_key !== vectors.root_public_key_base64)
            fail('root public key differs from the vector');
        signable++;
    }
    if (signable < 2)
        fail(`expected at least two signable cases, got ${signable}`);
    // 4. Canonical form: Go escaping, omitted empty ids, exact 64-bit integers.
    const base = find('valid').record.ticket;
    const edge = {
        ...base, ticket_id: 'tkt-ts-1', grant_id: '',
        resource: 'a<b>&c  \b\f\n\r\t\u0001\u007f"\\é',
        max_spend_nrn: 2n ** 64n - 1n, max_uses: '4294967295', root_epoch: '18446744073709551615',
    };
    const wantEdge = '{"schema":"knirv.resource_ticket.v1","ticket_id":"tkt-ts-1",'
        + '"resource":"a\\u003cb\\u003e\\u0026c\\u2028\\u2029\\b\\f\\n\\r\\t\\u0001\u007f\\"\\\\é",'
        + '"action":"invoke","cortex_id":"c1","connection_id":"conn-1","holder_pubkey":"02aa","audience":"gateway",'
        + '"max_spend_nrn":18446744073709551615,"max_uses":4294967295,"root_epoch":18446744073709551615,'
        + '"issued_at":1800000000,"expires_at":1800000060}';
    const gotEdge = utf8(canonicalResourceTicket(edge));
    if (gotEdge !== wantEdge)
        fail(`canonical edge form:\n got  ${gotEdge}\n want ${wantEdge}`);
    // A number above 2^53-1 has already been rounded by JSON.parse: refuse it, do not guess.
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
    throws(() => canonicalResourceTicket({ ...base, max_spend_nrn: 2 ** 60 }), /not an exact integer/, 'inexact max_spend_nrn');
    throws(() => canonicalResourceTicket({ ...base, max_uses: 2 ** 32 }), /out of range/, 'max_uses above u32');
    throws(() => canonicalResourceTicket({ ...base, root_epoch: -1 }), /out of range/, 'negative root_epoch');
    throws(() => canonicalResourceTicket({ ...base, audience: 7 }), /not a string/, 'numeric audience');
    // 5. The throwing form carries the same code, and the window helper agrees.
    const valid = find('valid');
    const roots = valid.trusted_roots_base64.map(fromB64);
    await verifyResourceTicket(valid.record, roots, valid.chain_id, 0, new Date(valid.now_unix * 1000));
    let thrown;
    try {
        await verifyResourceTicket(valid.record, roots, valid.chain_id, 8, new Date(valid.now_unix * 1000));
    }
    catch (error) {
        thrown = error;
    }
    if (!(thrown instanceof ResourceTicketError) || thrown.code !== 'ticket_epoch')
        fail(`old epoch threw ${String(thrown)}`);
    if (!/older than the accepted floor/.test(thrown.message))
        fail(`old epoch message = ${thrown.message}`);
    checkResourceTicketWindow(base, new Date((Number(base.expires_at) - 1) * 1000));
    throws(() => checkResourceTicketWindow(base, new Date(Number(base.expires_at) * 1000)), /expired/, 'window at expiry');
    throws(() => checkResourceTicketWindow(base, new Date((Number(base.issued_at) - 31) * 1000)), /future/, 'window before issue');
    return cases.length;
}
