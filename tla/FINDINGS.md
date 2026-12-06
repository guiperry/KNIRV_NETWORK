# Findings: TLA+/TLC and P audit, 2026-12-03 (EST)

Scope: the KNIRV_NETWORK working tree on cloud-eq, including uncommitted edits.
Phase 1 changed no production code. Phase 2 (same day, approved by the owner)
fixed every finding except M6; see "Phase 2 status" below. The severities are
the auditor's provisional judgement. The P test names in the ranked summary are
the phase-1 `OpenFinding*` names; they are now `*Fixed/*Recovers/*Refused`
positives plus `Broken*` negatives (table below).

- **Trace**: a summary of the TLC counterexample. The full trace is in
  `results/<cfg>__<prop>.log`.
- **P test**: names the `modp` test that reproduces the finding
  (`modp/scripts/run-tests.sh findings`).
- **Assumptions**: listed where the finding depends on behaviour that was not
  checked against the code.

Contents:
- Ranked summary
- One section per finding (H1-H4, M1-M8, L1-L3)
- Appendix: verification status

## Ranked summary

| Rank | ID | Severity | Finding | TLC property (violated) | P test |
|---|---|---|---|---|---|
| 1 | H1 | High | Checkpoint proof substitution lets anyone get an honest chain slashed | CheckpointFinality: NoGriefSlash (also in _attestonly) | OpenFindingCheckpointProofGrief |
| 2 | H4 | High | Xion send gate bypass: ungated legacy routes, and JSON key-case smuggling | XionGate: SendsAreAuthenticated, GatedRouteSendsAreAuthenticated | — |
| 3 | H2 | High | ProjectRollup overwrites FINAL records, and expired rollup projections slash the bond | CheckpointFinality: FinalStable, NoRollupSlash | OpenFindingCheckpointRollupOverwrite |
| 4 | H3 | High | Authority violations never clear, so finality halts and every window is slashed | CheckpointFinality: NoSlashWhileBlocked | OpenFindingCheckpointViolationCascade |
| 5 | M1 | Med-High | One failed post stalls the checkpoint poster permanently; a lost ack means no prover, so the window expires and is slashed | CheckpointPoster: NoStrandedGap, AdmittedHasProver, EventuallyAllAdmitted | OpenFindingPosterLostPostStall, OpenFindingPosterLostAckNoProver |
| 6 | M2 | Medium | A checkpoint can finalize on top of a rejected predecessor (happens with honest actors) | CheckpointFinality_honest: FinalPredecessorNotRejected | — |
| 7 | M3 | Medium | Error-node owner spoofing and ID squatting / context poisoning | ErrorVisibility: OwnerAuthentic, NoSquatting | OpenFindingErrorOwnerSpoof |
| 8 | M4 | Medium | A replica source data fault diverges the standby permanently | ReplicaFollower: DivergedOnlyOnFork | OpenFindingReplicationSourceFault |
| 9 | M5 | Medium | Rate limiter: eviction resets a key's budget (bypass), and a shard full of saturated keys refuses fresh keys (DoS) | DhtRateLimiter: PerKeyBudget, NoInnocentRefusal | — |
| 10 | M6 | Medium | Launcher retry: a crashed child is not detected; a kill failure can leave two backends running and the probe can hit the stale one | BackendStartRetry: RetryOnlyIfRunning, AtMostOneBackend, ReadyIsCurrent | — |
| 11 | M7 | Low-Med | Duplicate public error nodes after publishing a private node | ErrorVisibility(_honest): OnePublicPerSignature | OpenFindingErrorDuplicatePublic |
| 12 | L1 | Low | TURN failure budget check-then-count race | TurnFailureBudget: GuessBudget | — |
| 13 | L2 | Low | Replica divergence flag lost on restart when persistStatus fails | ReplicaFollower: ForkStaysDetected | — |
| 14 | L3 | Low | Rate limiter keying inconsistency: full IPv6 address vs /64; global SkipClean(true) | (inventory) | — |
| 15 | M8 | Low (latent) | Mining error-node / skill-proposal statuses have no guard and the code has a len==1 race | (inventory, no callers outside tests) | — |

## Phase 2 status (2026-12-03 EST)

Each spec now has a `Fixed` constant. Main/control cfgs model the fixed code
(`Fixed = TRUE`); `*_prefix*.cfg` keep the audited behaviour (`Fixed = FALSE`)
so the original counterexamples stay reproducible.

| ID | Status | Code (phase 2) | TLC after (main cfg / _prefix cfg) | P after |
|---|---|---|---|---|
| H1 | Fixed | KNIRVORACLE finality.go, types/checkpoint.go: a failed proof is refused (no reject, no slash); proof pinned only after it verifies; optional `proof_hash` binds an attestation to the proof | CheckpointFinality(+_attestonly): NoGriefSlash holds / _prefix VIOLATED | CheckpointProofGriefFixed pass; BrokenCheckpointProofGrief finds bug |
| H4 | Fixed | KNIRVGATEWAY xion_routes.go, server.go: method key matched case-insensitively; legacy /xion/rpc and /xion/rest go through the same gate and limiters (ungated proxies removed) | XionGate: both hold / _prefix both VIOLATED | (no P model) |
| H2 | Fixed | checkpoint_store.go, oracle.go, finality.go: rollup projections use their own key space; SubmitCheckpoint never overwrites a non-rejected record; sweeper skips projections | CheckpointFinality: FinalStable, NoRollupSlash hold / _prefix VIOLATED | CheckpointRollupOverwriteFixed pass; Broken* finds bug |
| H3 | Fixed | registry/authority.go, finality.go, routes: violations can be resolved (internal route, gated by `requireOperatorToken`, which accepts the launcher-generated `KNIRV_INTERNAL_AUTH_TOKEN` (no manual setup) or the optional `KNIRV_VERIFIER_REGISTRATION_TOKEN`; same gate as authority/report and verifiers/register); expiry paused while one is open; windows extended on resolution | CheckpointFinality: NoSlashWhileBlocked holds / _prefix VIOLATED | CheckpointViolationCascadeFixed pass; Broken* finds bug |
| M1 | Fixed | KNIRVCHAIN checkpoint/runtime.go, poster.go: pending checkpoint re-posted; continuity refusals reconciled against the Oracle (lost ack starts the prover; Oracle rewind rewinds the builder) | CheckpointPoster(+_liveness): all hold / _prefix VIOLATED | CheckpointPosterLostPost/LostAckRecovers pass; Broken* find bugs |
| M2 | Fixed | finality.go, registry.go: a successor finalizes only after its predecessor is FINAL (deferred then promoted); a window miss cascades to descendants (no slash) and rewinds the cursor | CheckpointFinality(_honest): FinalPredecessorNotRejected holds / _prefix VIOLATED | CheckpointRejectedPredecessorFixed, CheckpointOrderedFinality pass; Broken* finds bug |
| M3 | Fixed, with a residual | KNIRVGRAPH rpc.go, locator: commit signature verified when a verifier is installed; without one the private ID is bound to error_root | ErrorVisibility: OwnerAuthentic, NoSquatting hold; _noverifier: NoSquatting holds, OwnerAuthentic VIOLATED (the residual below) / _prefix both VIOLATED | ErrorOwnerSpoofRefused, ErrorVisibilityNoVerifierHonest pass; BrokenErrorOwnerSpoof finds bug |
| M4 | Fixed | replica/follower.go: data mismatches after a signed head are source faults (retry), not divergence; real forks still diverge | ReplicaFollower: DivergedOnlyOnFork holds / _prefix VIOLATED | ReplicationSourceFaultRecovers pass; BrokenReplicationSourceFault finds bug |
| M5 | Fixed, with a residual | dht_routes.go: per-shard per-generation count-min overflow sketch; eviction spills counts; a full saturated shard serves new keys via the sketch | DhtRateLimiter(+_roomy): all 3 hold / _prefix all VIOLATED | (no P model) |
| M6 | **Not fixed** (excluded by owner) | none (launcher.go untouched) | BackendStartRetry: unchanged, still VIOLATED | — |
| M7 | Fixed | locator: publishing refused when a public node with the same signature exists; public submissions dedup into a published owner-scoped node; `Current()` nil → private | ErrorVisibility: OnePublicPerSignature holds / _prefix VIOLATED | ErrorDuplicatePublicRefused pass; BrokenErrorDuplicatePublic finds bug |
| M8 | Fixed | KNIRVCHAIN mining/skill_mining.go: ValidateSkillProposal requires Proposed and an eligible error; ConfirmSkillNode resolves only an eligible error | (inventory; no spec) | (no P model) |
| L1 | Fixed | turn_credentials.go: failure slot reserved atomically before verification; refunded on success or 503 | TurnFailureBudget: GuessBudget holds / _prefix VIOLATED | (no P model) |
| L2 | Fixed (restated) | replica/follower.go: a failed divergence write is retried at the next Sync; `StatusDurable()` exposed | ReplicaFollower: DivergenceEventuallyDurable holds / _prefix VIOLATED. ForkStaysDetected was restated (only a fork whose write succeeded must stay detected) and holds in both | — |
| L3 | Fixed (keying); SkipClean reviewed, unchanged | DHT and Xion read limiters key on IPv4 / IPv6 /64 (`dhtClientKey`); with SkipClean the Xion gate fails closed on `..` and `//` (tested) | (inventory) | — |

Residuals: M3 — without a verifier installed the owner label is still
unauthenticated (squatting/poisoning is prevented, attribution is not). M5 —
count-min collisions can over-count and refuse an innocent key, only while its
shard is under pressure (3×16384 cells; ~0.2% per fresh key in a 5×-table flood
of single-request keys). L2 — the original property (flag survives a crash right
after a failed write) is unachievable without crashing; it was restated as
eventual durability with retry. H1 — with legacy attestations (no
`proof_hash`) a third party can still pin a proof whose binding verifies; it
cannot cause a slash.

---

## H1: Checkpoint proof-substitution griefing (slashes an honest chain)

**Code**
- `KNIRVORACLE/internal/oracle/types/checkpoint.go:137`: `AttestationMessage(leafIndex, checkpointHash, approved)` does not bind the transition proof or the proof system.
- `finality.go:357` `SubmitProofAttestation`: the caller-supplied `transitionProof` is pinned into `PendingTransitionProof` **before** the duplicate-attestation return.
- On quorum, a proof that fails verification → `rejectCheckpointLocked` (`finality.go:458`) → 10% bond slash.
- `routes/registry.go:130-131`: `/oracle/v3/finality` and `/finality/attest` have no caller authentication. `classMutating` only refuses them on a standby.
- Pending attestations, including the signatures, are publicly readable.

**Traces**
- CheckpointFinality.cfg, NoGriefSlash (shortest trace, 3 steps): Admit(w1) → HonestOneShotBroadcast(w1) → AttackerFinality(w1). The attacker replays the publicly broadcast honest finality record through `SubmitFinality` with a garbage proof, so w1 is REJECTED and the chain is slashed.
- CheckpointFinality_attestonly.cfg, NoGriefSlash (one-shot path disabled): Admit → Admit → HonestAttest(v1, w1, proof=none) → AttackerPinProof(v1, w1) → HonestAttest(v2, w1, proof=none). The attacker replays v1's public attestation with a garbage proof; dedup returns, but only after the pin. v2's attestation reaches quorum 2, the oracle verifies the pinned garbage, and w1 is REJECTED and slashed.
- `_honest` holds (3,541 states).

**Fix**
1. Bind `sha256(proofSystem‖transitionProof)` into `AttestationMessage`. Verifiers sign the proof they checked; the oracle accepts only attestations whose proof hash matches.
2. Do dedup and signature checks first, then pin. Never let a later caller overwrite a pinned proof.
3. Never slash for a proof the chain did not sign: require the proof to be signed by the chain's checkpoint key, or treat a failed proof as "not final yet" rather than rejecting.
4. Authenticate both routes (verifier set membership at minimum). Consider not exposing the raw pending signatures.

## H4: Xion gate bypass

**Code**
- `KNIRVGATEWAY/internal/server/server.go:458` and `:463`: the legacy `/xion/rpc/` and `/xion/rest/` prefixes still proxy to Xion **without** the send gate.
- `xion_routes.go:69` `xionJSONMethod` decides the method from the exact key `"method"`. Go `encoding/json`, which the upstream CometBFT RPC request decoding uses, matches struct keys case-insensitively, and the last match wins.

**Trace**
- XionGate_legacyonly: an unauthenticated `broadcast_tx_sync` via `/xion/rpc/` reaches upstream.
- XionGate_caseonly: the body `{"method":"status","Method":"broadcast_tx_sync"}` on `/api/xion/rpc` is classified as `status` (a read) and passes unauthenticated, while upstream executes `broadcast_tx_sync`.
- XionGate_fixed holds.

**Verified on cloud-eq** with a scratch program (`~/knirv-tla-work/xioncheck/main.go`, outside the repo). It contains the gateway's `xionJSONMethod` copied verbatim and a CometBFT-shaped struct decoded with `encoding/json`. Output:
`gate sees method="status"`, `upstream (encoding/json) sees method="broadcast_tx_sync"`.

**Assumption**: the deployed Xion node decodes the request the same way (struct-tag `json:"method"` via `encoding/json`). This was not tested against a live node or against the vendored CometBFT source.

**Fix**
1. Delete the legacy prefixes, or route them through the same gate.
2. In the gate, decode JSON with case-insensitive key collection, and reject any body with more than one key equal to `method` under `strings.EqualFold`. Reject batches whose elements fail the same test. Alternatively, forward the re-encoded canonical request instead of the raw bytes.

## H2: ProjectRollup overwrites finality records; projected rollups get slashed

**Code**
- `KNIRVORACLE/internal/oracle/checkpoint_store.go:365` `ProjectRollup`, called from `oracle.go:570` `SubmitRollup`, writes `records[(chain,start)]` unconditionally, even over a FINAL record.
- `finality.go:428` `sweepExpired` treats a projected rollup record like any pending checkpoint, so when its window passes → `rejectCheckpointLocked` → bond slash.

**Trace**
- FinalStable: Admit(w1) → HonestOneShotBroadcast → HonestOneShotDeliver (w1 FINAL) → ProjectRollup(w1), which overwrites the FINAL record.
- NoRollupSlash: Admit → ProjectRollup(w1) → Expire(w1) → slashed.

**Fix**
- Keep rollup projections in a separate keyspace, or tag them by `Source` and skip `Source != ""` in sweep and reject.
- Refuse to overwrite an existing record (above all a FINAL one) and return a conflict error.

## H3: Authority-violation cascade

**Code**
- `KNIRVORACLE/internal/oracle/registry/authority.go` records violations but has no resolve/clear path.
- `finality.go:259` `SubmitFinality` refuses while any violation is recorded. Every later checkpoint can then only expire, and each expiry slashes.

**Trace** (NoSlashWhileBlocked): Admit(w1) → RecordViolation → Expire(w1) → slashed while finality was refused by the oracle itself.

**Fix**
- Add an authenticated resolution path (an operator- or governance-signed clear).
- While the oracle is refusing finality, pause the expiry clock and the slashing for affected chains, or scope the block to the offending chain or operator.

## M1: Checkpoint poster stall and lost-ack expiry

**Code**
- `KNIRVCHAIN/internal/checkpoint/builder.go:132` `Finalize` advances `lastEnd` before the post is attempted.
- `runtime.go:123` `process` logs a failed post and moves on, with no retry. Every later checkpoint starts after the missing window, so the oracle rejects it as non-contiguous forever.
- If the request succeeds but the response is lost, the oracle has an admitted checkpoint with no prover or attester, so it expires and is slashed (and H3/M2 interact).

**Trace**
- NoStrandedGap: Build/Finalize(w1) → PostLost(w1). The cursor has already moved past w1 and nothing will re-post it, so every later post is non-contiguous.
- AdmittedHasProver: Build(w1) → PostAckLost(w1). The Oracle admitted w1, but the poster thinks the post failed, so no prover runs.
- EventuallyAllAdmitted (liveness): Build → PostAckLost(w1) → Build → Expire(w1) → PostOk → ProveAndFinalize(w2) → Build → PostLost → stuttering forever.
- `_nofault` holds every property.

**Fix**
1. Advance the cursor only after a 2xx response.
2. Make posting idempotent: on "already admitted" with a matching hash, treat it as success and continue to proving.
3. Retry with backoff.
4. On startup and after an error, reconcile with the oracle's cursor for the chain.

## M2: Finalization on top of a rejected predecessor

**Code**
- The registry cursor advances at admission and is not rolled back when a checkpoint is rejected.
- `finality.go:178` `verifyTransitionProof` takes the pre-state root from the predecessor record regardless of its status (around lines 198-206).

**Trace** (violated even in `_honest`, so no attacker is needed): Admit(w1) → Admit(w2) → Expire(w1) (REJECTED + slash) → HonestOneShotBroadcast(w2) → HonestOneShotDeliver(w2) → w2 FINAL on top of rejected w1.

**Fix**: require the predecessor to be FINAL (or the genesis) before finalizing, or cascade-reject descendants and rewind the cursor.

## M3: Error-node owner spoofing / squatting

**Code**: `KNIRVGRAPH/internal/network/rpc.go:765` `createErrorCommit`. The owner is taken from the request's `signer_id` without verifying a signature. Private nodes get an owner-scoped ID that anyone can compute.

**Trace**
- OwnerAuthentic: Spoofer submits as the victim.
- NoSquatting: Spoofer pre-creates the victim's owner-scoped private ID; the victim's later submit dedups to it, so the victim reads the attacker's body (context poisoning).
- `_honest` holds both.

**Fix**: verify a signature over the body by `signer_id` (or derive the owner from the authenticated session). On an ID collision with a different body, refuse rather than dedup.

## M4: Replica source fault leads to permanent divergence

**Code**
- `KNIRVORACLE/internal/oracle/replica/follower.go:371` `applyHead`: a correctly signed head whose unsigned leaves, state, registry or aux data do not match calls `markDiverged` (`:584`). Diverged is absorbing.
- `SyncSources` (`:240`) then stops instead of trying the next source.

**Trace** (DivergedOnlyOnFork): a single SyncBadSource step → diverged with no fork. `_honest` holds.

**Fix**: treat a mismatch under a valid signed head as a source error (`ErrGap` or retry another source), and reserve divergence for conflicting signed heads.

## M5: Fixed-window rate limiter eviction

**Code**: `KNIRVGATEWAY/internal/server/dht_routes.go`, the per-shard map with capacity (same pattern in the Xion read limiter).
- When a shard is full, non-saturated entries are evicted, so their counts reset.
- If every entry is saturated, a new key is refused.

**Trace**
- PerKeyBudget: Allow(k1) → Allow(k2) → Allow(k3) (shard full, so k1 is evicted) → Allow(k1) → Allow(k1). That is 3 grants to k1 in one window (limit 2).
- NoInnocentRefusal: Allow(k1)×2 → Allow(k2)×2 (both saturated) → Allow(k3) is refused even though k3 sent nothing.
- `_roomy` (Cap=3) holds over 317,461 states.

**Fix**: when full, evict the oldest-window entries first and never reset a key still inside its window. For example, keep a coarse overflow counter per shard and apply the limit to evicted keys through it. Alternatively, size shards for the worst case and refuse only the saturated key, not unrelated keys.

## M6: Launcher backend start/retry (uncommitted code)

**Code**: `KNIRVSERVER/internal/launcher/launcher.go` (around 4030-4090 and 4236-4280, uncommitted user edits).
- The health loop never checks whether the child process has exited. A crashed backend is waited on until the 30-minute timeout and then retried as a "timeout", contrary to the stated intent.
- The SIGKILL/zombie path returns even if the old child survives, so the retry can start a second backend. The readiness probe can then be answered by the old child's socket.

**Trace**
- RetryOnlyIfRunning (also with `_cleankill`): Spawn → ChildCrash → Timeout. The crash is only noticed as a timeout.
- AtMostOneBackend: Spawn → Timeout → Stop (the kill fails, so the old child lives) → Spawn.
- ReadyIsCurrent: the same, then ChildReady(old child 1) → ProbeOk. Readiness came from the stale child.

**Fix**
1. Select on the `cmd.Wait()` result inside the health loop, and fail fast (or retry) on exit.
2. Before retrying, confirm the old PID is gone (wait with a deadline) and that its port is free. Otherwise mark the attempt failed rather than spawning.
3. Bind readiness to the new child, for example a per-spawn token in the health response.

The user is actively editing this file, so coordinate before touching it.

## M7: Duplicate public error nodes

Publishing a private node (with an owner-scoped ID) while a global public node with the same signature exists creates a second public node. `_honest` is violated too.

Also: `Current()` treats a nil record as public, while `effectiveVisibility` treats a missing record as private. Pick one (private is the safe default).

**Fix**: on publish, look up the global ID first and merge into it.

## L1: TURN failure-budget race

**Code**: `turn_credentials.go:164-207`. The handler checks the count, verifies, and only then increments.

**Trace**: Check(r1) → GuessAndCount(r1) → Check(r2) → Check(r3) → GuessAndCount(r2) → GuessAndCount(r3). That is 3 guesses verified against a limit of 2.

**Fix**: reserve the slot atomically before verifying (increment first, refund on success).

## L2: Divergence lost on restart

**Code**: `markDiverged` ignores the error from `persistStatus`. If a crash follows the failed write, the follower resumes as synced.

**Trace** (ForkStaysDetected): SyncGood → SyncBadSource (diverged, but the persist write fails) → Fork → Restart. After the restart the follower is no longer marked diverged, even though a real fork now exists.

**Fix**: on a persist error, retry or crash closed. Stop serving until the status is durable.

## L3: Rate limiter key inconsistency

The DHT and Xion read limiters key on the full IPv6 address (`dhtClientIP`), while TURN uses /64, so an IPv6 host can rotate addresses within its /64. Use /64 consistently.

Separately, `dht_routes.go:458` `r.SkipClean(true)` is applied to the main router and affects every route. Review it against the path-based gates (for example, `//xion/rpc` and `..` handling).

## M8: Mining lifecycle (latent)

**Code**: `KNIRVCHAIN/internal/mining`.
- `ValidateSkillProposal` has no status guard and the statuses are not terminal.
- `ConfirmSkillNode` sets the error node to Resolved under a len==1 race.

No callers outside tests. Add guards before wiring it up.

---

## Appendix: verification status

- **TLC**: every cfg was run with `run_tlc.sh` on cloud-eq (TLC 2026.12.03, Java 17, 2 workers), finishing 2026-12-03 20:33 EST.
  - 45 property runs completed and none timed out or errored: 27 VIOLATED, 18 hold.
  - Verdicts are in `results/SUMMARY.txt`. The same verdicts were obtained in an earlier run on a separate machine.
- **P**: compiled on cloud-eq (Build succeeded, 0 warnings/errors) and checked with `modp/scripts/pcheck_all.sh` at 1000 schedules per test (output in `results/P_CHECK_RESULTS.txt`): 20/20 positive pass, 13/13 Broken* find their bug. All 8 `OpenFinding*` tests find bugs at 1000 schedules, each on its intended assertion.
- **Phase 2 TLC** (after the fixes): `run_tlc.sh` over all 28 cfgs on cloud-eq (2 workers, 1800 s limit per run), finished 2026-12-03 ~22:09 EST. 75 property runs, none timed out or errored: 49 hold, 26 VIOLATED. Every VIOLATED run is either a `_prefix*` cfg (pre-fix reproduction, expected), BackendStartRetry (M6, not fixed: 4 runs), or ErrorVisibility_noverifier OwnerAuthentic (the M3 residual). Every main and control cfg of a fixed finding holds.
- **Phase 2 P**: `modp/scripts/pcheck_all.sh`, 1000 schedules per test (`results/P_CHECK_RESULTS.txt`): 31/31 positives pass, 22/22 `Broken*` find their bug, no `OpenFinding*` tests remain.
- **Phase 2 Go**: build and tests for KNIRVORACLE ./internal/oracle/..., KNIRVCHAIN ./internal/checkpoint/... ./internal/mining/..., KNIRVGATEWAY ./internal/server/..., KNIRVGRAPH ./internal/network/... ./internal/locator/...: all pass before (baseline) and after.
- **Not verified**:
  - H4: behaviour against a live Xion node.
  - H1: whether production verifiers actually publish the attestation signature before quorum (the model assumes pending attestations are readable, as the GET route exposes).
  - Any of the provisional severities against deployment exposure.

### Appendix: operator-token unification (single host)

Oracle operator routes (`verifiers/register`, `authority/report`, `authority/resolve`, `replication/clear-divergence`) share one gate, `requireOperatorToken`, in `KNIRVORACLE/internal/oracle/routes/authority.go`. It accepts `Authorization: Bearer <token>` where the token equals a configured, non-empty `KNIRV_INTERNAL_AUTH_TOKEN` (generated at startup by the KNIRVSERVER launcher, in memory only, so no operator setup is needed) or the optional `KNIRV_VERIFIER_REGISTRATION_TOKEN`. Comparison is constant time over every configured token. If neither is set the routes return 403 (fail closed). `handleRegisterVerifier` no longer carries its own inline check.

Delivery to the Oracle process: the token reaches it by environment inheritance (launcher -> backend_server -> `knirvoracle.Manager.Start`, which uses `os.Environ()` plus overrides). It is now also forwarded explicitly in the launcher's failover Oracle manager (`KNIRVSERVER/internal/launcher/oracle_env.go`, used from `bao_start.go`) and in KNIRV_CORP's `initOracleManager` (`cmd/backend_server/oracle_env.go`). The value is never logged.

Trade-off: the token is shared by Oracle, Gateway, Chain, Graph and ulorad, so a leak from any one of them also grants Oracle operator rights. The internal route table is served on a 0600 unix socket; `authority/report` and `replication/clear-divergence` are on the public mux and remain token-gated. The token changes on each launcher restart unless the operator supplies `KNIRV_INTERNAL_AUTH_TOKEN`. Multi-host deployments need the same value on every host (see the assessment in the phase-2 report); that is not built.
