// T-821 co-author test (t2j): the npm binding of RouteVerify must return what the Rust
// core decodes, for the shared vector testvectors/models/route_verify.json (the same
// file the Go twin runs). Verify present, absent/null (null, no error), malformed
// (error, never a zero value), and several events (last wins).
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { initLocal } from "../local.js";
import { lastRouteVerify, routeVerifyOf } from "../models/index.js";

await initLocal(); // the verify decode runs in the Rust core

const vec = JSON.parse(await readFile(new URL("../../testvectors/models/route_verify.json", import.meta.url), "utf8"));

test("verify present decodes to the vector's trace", () => {
  const c = vec.event_cases.present;
  const got = routeVerifyOf(c.event);
  assert.deepEqual(got, c.want);
  assert.ok(got.gate && got.mode, "gate and mode must be decoded");
});

test("verify absent or null is null, not an error", () => {
  assert.equal(routeVerifyOf(vec.event_cases.absent.event), null);
  assert.equal(routeVerifyOf(vec.event_cases.null.event), null);
});

test("malformed verify is an error, never a zero value", () => {
  for (const name of ["malformed_type", "malformed_missing_mode", "malformed_not_object"]) {
    assert.throws(() => routeVerifyOf(vec.event_cases[name].event), undefined, name);
  }
});

test("several events: last verify wins", () => {
  const c = vec.routing_cases.last_wins;
  assert.deepEqual(lastRouteVerify(c.routing), c.want);
  assert.equal(lastRouteVerify(vec.routing_cases.none.routing), null);
});
