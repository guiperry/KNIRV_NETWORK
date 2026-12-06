# KNIRV_NETWORK TLA+ models

Audit of 2026-12-03 (EST). These are TLA+ models of the hidden state machines
that govern KNIRV_NETWORK, each checked exhaustively by TLC within small,
finite bounds. They were written against the working tree **including the
uncommitted edits** in KNIRVGATEWAY, KNIRVGRAPH and KNIRVSERVER at that date.
They model the code as it is, not as it should be: a VIOLATED property is a
finding (see `FINDINGS.md`). Most specs also have an honest/no-fault/fixed
control cfg, so you can tell a real attack apart from a modelling artefact.

## Running

```bash
# needs Java 11+ and tla2tools.jar (default ~/.local/share/tla/tla2tools.jar)
tla/run_tlc.sh                 # every cfg, one TLC run per property
tla/run_tlc.sh 'Checkpoint*'   # subset
# env: TLA2TOOLS, JAVA, TLC_WORKERS (default 2), TLC_TIMEOUT (seconds, default 1800)
```

The script uses `Foo_variant.cfg` to check `Foo.tla`. TLC stops at the first
violation, so the script runs each INVARIANT/PROPERTY in a separate TLC run
(with TypeOK). Logs and counterexample traces go to `results/<cfg>__<prop>.log`,
and verdicts to `results/SUMMARY.txt`.

## Phase 2 (fixes): `Fixed` constant and `_prefix` cfgs

Since the phase-2 fixes (2026-12-03 EST), every spec except
`BackendStartRetry` (finding M6, not fixed by decision) has a `Fixed`
constant:

* the main cfg and its honest/no-fault/roomy controls set `Fixed = TRUE` and
  model the fixed code; every property must hold;
* each `*_prefix*.cfg` sets `Fixed = FALSE` and reproduces the audited
  (pre-fix) behaviour; its properties are expected to be VIOLATED, which keeps
  the original counterexamples reproducible.

`run_tlc.sh` maps `Foo_prefix.cfg` and `Foo_prefix_bar.cfg` to `Foo.tla` as it
does any other variant. The phase-1 `XionGate_caseonly/_legacyonly/_fixed`
cfgs were renamed `XionGate_prefix_caseonly/_prefix_legacyonly/_prefix_control`.
`FINDINGS.md` records the status of each finding and the before/after verdicts.

## State-machine inventory

| # | Machine | Code | States | Transitions (actions) | Invariants checked | Spec |
|---|---------|------|--------|-----------------------|--------------------|------|
| 1 | Oracle checkpoint finality | KNIRVORACLE/internal/oracle/{finality.go, checkpoint_store.go, oracle.go}, types/checkpoint.go, routes/registry.go | per (chain,start) record: absent → PENDING → FINAL / REJECTED(+slash 10% bond); chain cursor; authority-violation gate | Admit (cursor check, advance), SubmitProofAttestation (pin proof, dedup, quorum ⌈2/3⌉, verify proof → final or reject+slash), SubmitFinality one-shot, ProjectRollup, sweepExpired, RecordViolation | NoGriefSlash, NoRollupSlash, NoSlashWhileBlocked, FinalStable, FinalPredecessorNotRejected | CheckpointFinality.tla (+_honest, _attestonly) |
| 2 | KNIRVCHAIN checkpoint poster | KNIRVCHAIN/internal/checkpoint/{builder.go, runtime.go} | builder lastEnd; per-window built/posted/admitted/proved | Finalize (advances lastEnd), Post (ok / lost-request / lost-ack / rejected-non-contiguous), Prove | NoStrandedGap, AdmittedHasProver, ◇ EventuallyAllAdmitted | CheckpointPoster.tla (+_nofault, _liveness) |
| 3 | Oracle replica follower | KNIRVORACLE/internal/oracle/replica/follower.go | synced(h) / gap / diverged (absorbing); persisted status | SyncSources loop, applyHead (verify signed head, check unsigned data), markDiverged (persistStatus), crash/restart | DivergedOnlyOnFork, ForkStaysDetected | ReplicaFollower.tla (+_honest) |
| 4 | KNIRVGRAPH error-node visibility/dedup | KNIRVGRAPH/internal/network/rpc.go (createErrorCommit), graph visibility helpers | per ID: absent / private(owner) / public; ID = global hash or owner-scoped hash | Submit private/public (signer_id unverified), Publish, Read | OwnerAuthentic, NoSquatting, OnePublicPerSignature, PublicReadOnlyPublic | ErrorVisibility.tla (+_honest) |
| 5 | Gateway fixed-window rate limiter | KNIRVGATEWAY/internal/server/dht_routes.go (+ Xion read limiter) | per shard: map key → (window, count), capacity Cap | Request (grant/refuse), window roll, eviction when full | PerKeyBudget, NoInnocentRefusal | DhtRateLimiter.tla (+_roomy) |
| 6 | TURN credential failure budget | KNIRVGATEWAY/internal/server/turn_credentials.go:164-207 | per /64: failure count in window | concurrent Check → Verify → Count | GuessBudget | TurnFailureBudget.tla |
| 7 | Xion RPC send gate | KNIRVGATEWAY/internal/server/{xion_routes.go, server.go:456-465} | request → gated route / legacy route → upstream method | Classify (xionJSONMethod), Auth, Forward; upstream decodes method case-insensitively, last key wins | SendsAreAuthenticated, GatedRouteSendsAreAuthenticated | XionGate.tla (+_prefix, _prefix_legacyonly, _prefix_caseonly, _prefix_control) |
| 8 | KNIRVSERVER launcher backend start/retry | KNIRVSERVER/internal/launcher/launcher.go (~4030-4090, ~4236-4280, uncommitted) | Idle → Starting → Healthy / Timeout → Killing → Retry / Failed; child alive/exited | Spawn, child exit, health probe, timeout, kill (may fail: zombie), retry | RetryOnlyIfRunning, AtMostOneBackend, ReadyIsCurrent | BackendStartRetry.tla (+_cleankill) |
| 9 | KNIRVCHAIN mining: error-node / skill proposal lifecycle | KNIRVCHAIN/internal/mining | Open, InProgress, Resolved, Validated, Rejected | ValidateSkillProposal (no status guard), ConfirmSkillNode (len==1 race) | none (inventory only; no callers outside tests) | — |
| 10 | Authority record chain / scope / session / rollout | KNIRVSERVER/internal/authority, KNIRVORACLE registry/authority.go | covered by the existing P models (modp/components/authority) | — | P monitors | P only |

Machines 1-4 are also modelled in P (`modp/`), as `OpenFinding*` tests.
Machines 5-8 are synchronous request handlers with no message passing, so
they are modelled in TLA+ only.

## Bounds (small-scope hypothesis)

The constants are in each cfg. TLC is exhaustive **within** these bounds, not
beyond them. For example: CheckpointFinality has 2 windows, 3 verifiers and
quorum 2; DhtRateLimiter has 1 shard, Cap=2, limit 2 and 3 keys;
TurnFailureBudget has 4 concurrent requests and limit 2; BackendStartRetry has
MaxAttempts=2.
