# Epoch fencing rollout (T-222 E5)

Standby promotion fences the old active by epoch: replicas refuse heads below
their epoch high-water (E2), and gateways refuse tickets below their epoch floor
(E4). Both only work on nodes that run the epoch-enforcing code. A replica on an
old binary ignores the epoch and would follow the fenced old active (design
F5). So promotion is refused until every known replica and gateway is current.

## The rule (`internal/oracle/rollout`)

- **Current** means a member reported protocol version `ProtocolEpochEnforced`
  (2) or higher, within `DefaultMaxReportAge` (10 min), and not more than
  `MaxClockSkew` (2 min) in the future.
- **A gateway** must also report `EpochSource` = `verified_head`: its epoch
  floor is raised, raise-only, from signed replication heads it verified
  against the trusted root keys (owner OQ-40 A, 2026-12-11; unit E4, which takes
  the maximum verified epoch across its head sources). A gateway with any
  other source (none, or an operator-set floor) cannot fence the old active.
- **Members** are every known replica and gateway. An empty set refuses
  (`ErrNoMembers`). A report from an id outside the set never counts.
- **Refusal** is `ErrNotCurrent` and names every laggard with a reason:
  `no_report`, `old_version`, `stale_report`, `future_report` or (gateways
  only) `no_head_epoch_source`.
  `Check` returns the same list as data, for the operator's status view.

## Upgrade order

1. **Gateways and standbys first.** They only enforce; an upgraded standby at
   the current epoch behaves exactly like an old one until a promotion happens.
2. **The active last.** It keeps producing the same epoch until promoted.
3. **Confirm** each member reports version 2, and each gateway reports the
   `verified_head` epoch source (the status view lists laggards).
4. Only then is a promotion admitted.

There is no mixed-version promotion and no override flag. A member that cannot
be upgraded must be removed from the member set by its own change, not waved
through.

## Not yet live (held)

- **The head version bump.** Heads still carry `version: 1`. The SDK core
  accepts only version 1 (`KNIRVSDK/core/src/replication.rs`), so emitting
  version 2, and accepting both while the fleet upgrades, is an SDK core change
  and a wasm release. That needs the owner's word (T-230 rule) and is its own
  SDK unit.
- **How members report.** The signed pull request has no version field (its
  payload is canonicalised by the core), and a promoting standby must read the
  member set and reports while the active may be down, so they have to come
  from a head-committed source. That channel is a design follow-up. Until it
  exists, the promotion entry point (E3) has no reports to pass, and every
  promotion is refused with `no_report` (fail closed).
