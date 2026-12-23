import { canonicalResourceTicketV2, validMaxSpendNrn, verifyResourceTicketV2Detail, RESOURCE_TICKET_MAX_SPEND_DIGITS, RESOURCE_TICKET_SCHEMA_V2, CHAIN_DOMAIN, PURPOSE_RESOURCE_TICKET, MAX_RESOURCE_TICKET_LIFETIME_SECONDS, RESOURCE_TICKET_CLOCK_SKEW_SECONDS, } from './signing.js';
function fail(message) {
    throw new Error(message);
}
const fromB64 = (value) => Uint8Array.from(atob(value), (c) => c.charCodeAt(0));
/**
 * Resource ticket v2 parity (T-5). Every case in testvectors/signing/resource_ticket_v2.json
 * must give the same result code here as in go-package/signing (TestResourceTicketV2Vectors)
 * and core/tests/resource_ticket_v2_vectors.rs. Returns the number of cases checked.
 */
export async function runResourceTicketV2Vectors(vectors) {
    if (vectors.schema_version !== 'knirv.testvector.resource_ticket.v2')
        fail(`schema_version = ${vectors.schema_version}`);
    if (vectors.domain !== CHAIN_DOMAIN)
        fail(`domain = ${vectors.domain}`);
    if (vectors.purpose !== PURPOSE_RESOURCE_TICKET)
        fail(`purpose = ${vectors.purpose}`);
    if (vectors.ticket_schema !== RESOURCE_TICKET_SCHEMA_V2)
        fail(`ticket_schema = ${vectors.ticket_schema}`);
    if (vectors.max_lifetime_seconds !== MAX_RESOURCE_TICKET_LIFETIME_SECONDS)
        fail('max_lifetime_seconds differs');
    if (vectors.clock_skew_seconds !== RESOURCE_TICKET_CLOCK_SKEW_SECONDS)
        fail('clock_skew_seconds differs');
    if (vectors.max_spend_digits !== RESOURCE_TICKET_MAX_SPEND_DIGITS)
        fail('max_spend_digits differs');
    const cases = vectors.cases;
    if (!Array.isArray(cases) || cases.length < 25)
        fail(`expected the full case list, got ${cases?.length}`);
    const mismatches = [];
    for (const testCase of cases) {
        const verdict = await verifyResourceTicketV2Detail(testCase.record, testCase.trusted_roots_base64.map(fromB64), testCase.chain_id, testCase.min_epoch, new Date(testCase.now_unix * 1000));
        const got = verdict.valid ? 'ok' : verdict.code;
        if (got !== testCase.expect)
            mismatches.push(`${testCase.name}: got ${got}, want ${testCase.expect}`);
        if (testCase.canonical_base64 !== undefined) {
            const want = fromB64(testCase.canonical_base64);
            const got = canonicalResourceTicketV2(testCase.record.ticket);
            if (got.length !== want.length || got.some((byte, i) => byte !== want[i])) {
                mismatches.push(`${testCase.name}: canonical bytes differ from the vector`);
            }
        }
    }
    if (mismatches.length > 0)
        fail(`resource ticket v2 vector mismatches:\n${mismatches.join('\n')}`);
    return cases.length;
}
/** The max_spend_nrn format contract, checked directly. */
export function checkMaxSpendFormat() {
    for (const ok of ['1', '18446744073709551616', '99999999999999999999']) {
        if (!validMaxSpendNrn(ok))
            fail(`${ok} must be accepted`);
    }
    for (const bad of ['', '0', '0100', '123456789012345678901', '1e3', '-5', '1.5', ' 1']) {
        if (validMaxSpendNrn(bad))
            fail(`${JSON.stringify(bad)} must be refused`);
    }
}
