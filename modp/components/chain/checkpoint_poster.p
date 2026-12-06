// checkpoint_poster.p - KNIRVCHAIN checkpoint builder -> poster -> Oracle
// admission, audited 2026-12-03 against
//   packages/KNIRVCHAIN/internal/checkpoint/builder.go  (Finalize advances
//     lastEnd before the post)
//   packages/KNIRVCHAIN/internal/checkpoint/runtime.go  (process posts once;
//     proveAndVerify runs only after a 2xx; failures are never re-posted)
//   packages/KNIRVCHAIN/internal/checkpoint/poster.go   (PostCheckpoint,
//     postJSON retries 5xx/timeouts, non-idempotent)
//   packages/KNIRVORACLE/internal/oracle/registry/registry.go
//     (VerifyCheckpointQuorum: start must be LastHeight+1)
//
// Phase 2: cfg.fixed=true models the fixed runtime.go (FINDINGS M1): a
// checkpoint stays pending until acknowledged and is re-posted before any
// new one is built; a continuity refusal (or a lost response) triggers a
// reconcile against the Oracle cursor: already admitted -> treat as delivered
// and start the prover; Oracle behind -> rewind the builder to its cursor.
// fixed=false keeps the audited behaviour (Broken* tests).
//
// Transport outcomes (fault): 0 delivered, 1 lost before the Oracle,
// 2 committed by the Oracle but the response lost.

event eCpPost: (cp: int, fault: int, caller: machine);
event eCpPostResult: (cp: int, ok: bool);
event eCpQueryCursor: (caller: machine);
event eCpCursor: (cursor: int);

// Monitor-only observations.
event ePosterBuilt: (cp: int);
event eOracleAdmittedCp: (cp: int);
event ePosterProverStarted: (cp: int);
event ePosterDone;

machine CheckpointOracleCursor {
    var cursor: int;

    start state Active {
        entry {
            cursor = 0;
        }

        on eCpPost do (p: (cp: int, fault: int, caller: machine)) {
            if (p.fault == 1) {
                send p.caller, eCpPostResult, (cp = p.cp, ok = false);
                return;
            }
            if (p.cp != cursor + 1) {
                // non-contiguous start: 4xx, not retried
                send p.caller, eCpPostResult, (cp = p.cp, ok = false);
                return;
            }
            cursor = p.cp;
            announce eOracleAdmittedCp, (cp = p.cp,);
            // fault 2: committed, but the poster sees an error
            send p.caller, eCpPostResult, (cp = p.cp, ok = (p.fault == 0));
        }

        on eCpQueryCursor do (q: (caller: machine)) {
            // GET /oracle/v3/registry/<chain> (last_height) and the
            // checkpoint list.
            send q.caller, eCpCursor, (cursor = cursor,);
        }
    }
}

machine CheckpointPosterRuntime {
    var oracle: machine;
    var lastEnd: int;
    var total: int;
    var faultAt: int;
    var faultKind: int;
    var f: int;
    var fixed: bool;
    var pending: int;

    start state Init {
        entry (cfg: (total: int, faultAt: int, faultKind: int, fixed: bool)) {
            fixed = cfg.fixed;
            pending = 0;
            oracle = new CheckpointOracleCursor();
            lastEnd = 0;
            total = cfg.total;
            faultAt = cfg.faultAt;
            faultKind = cfg.faultKind;
            goto Building;
        }
    }

    state Building {
        entry {
            if (lastEnd >= total) {
                announce ePosterDone;
                goto Idle;
            } else {
                // builder.Finalize: lastEnd advances before the post.
                lastEnd = lastEnd + 1;
                announce ePosterBuilt, (cp = lastEnd,);
                f = 0;
                if (lastEnd == faultAt) {
                    f = faultKind;
                }
                send oracle, eCpPost, (cp = lastEnd, fault = f, caller = this);
                goto Posting;
            }
        }
    }

    state Posting {
        on eCpPostResult do (r: (cp: int, ok: bool)) {
            if (r.ok) {
                announce ePosterProverStarted, (cp = r.cp,);
                goto Building;
            }
            if (!fixed) {
                // SubmitFailed is recorded; nothing ever re-posts it.
                goto Building;
            }
            pending = r.cp;
            send oracle, eCpQueryCursor, (caller = this,);
            goto Reconciling;
        }
    }

    state Reconciling {
        on eCpCursor do (c: (cursor: int)) {
            if (c.cursor >= pending) {
                // Already admitted (lost response): delivered; start proving.
                announce ePosterProverStarted, (cp = pending,);
                pending = 0;
                goto Building;
            }
            if (c.cursor < pending - 1) {
                // Oracle is behind (e.g. rewound after a window miss).
                lastEnd = c.cursor;
                pending = 0;
                goto Building;
            }
            // Lost before the Oracle: re-post the pending checkpoint.
            send oracle, eCpPost, (cp = pending, fault = 0, caller = this);
            goto Posting;
        }
    }

    state Idle { }
}

spec CheckpointPosterMonitor observes ePosterBuilt, eOracleAdmittedCp, ePosterProverStarted, ePosterDone {
    var built: int;
    var admitted: set[int];
    var proving: set[int];
    var c: int;

    start state Monitoring {
        entry {
            built = 0;
        }
        on ePosterBuilt do (b: (cp: int)) {
            built = b.cp;
        }
        on eOracleAdmittedCp do (a: (cp: int)) {
            admitted += (a.cp);
        }
        on ePosterProverStarted do (p: (cp: int)) {
            proving += (p.cp);
        }
        on ePosterDone do {
            assert sizeof(admitted) == built, "every checkpoint the builder finalized is eventually admitted by the Oracle";
            foreach (c in admitted) {
                assert c in proving, "every admitted checkpoint gets a prover (otherwise it can only expire and be slashed)";
            }
        }
    }
}

machine CheckpointPosterMain {
    start state Init {
        entry {
            new CheckpointPosterRuntime((total = 3, faultAt = 0, faultKind = 0, fixed = true));
        }
    }
}

machine CheckpointPosterLostPostMain {
    start state Init {
        entry {
            new CheckpointPosterRuntime((total = 3, faultAt = 2, faultKind = 1, fixed = true));
        }
    }
}

machine CheckpointPosterLostAckMain {
    start state Init {
        entry {
            new CheckpointPosterRuntime((total = 3, faultAt = 2, faultKind = 2, fixed = true));
        }
    }
}

machine CheckpointPosterLostPostBrokenMain {
    start state Init {
        entry {
            new CheckpointPosterRuntime((total = 3, faultAt = 2, faultKind = 1, fixed = false));
        }
    }
}

machine CheckpointPosterLostAckBrokenMain {
    start state Init {
        entry {
            new CheckpointPosterRuntime((total = 3, faultAt = 2, faultKind = 2, fixed = false));
        }
    }
}

module CheckpointPosterModule = { CheckpointPosterMain, CheckpointPosterRuntime, CheckpointOracleCursor };
module CheckpointPosterLostPostModule = { CheckpointPosterLostPostMain, CheckpointPosterRuntime, CheckpointOracleCursor };
module CheckpointPosterLostAckModule = { CheckpointPosterLostAckMain, CheckpointPosterRuntime, CheckpointOracleCursor };
module CheckpointPosterLostPostBrokenModule = { CheckpointPosterLostPostBrokenMain, CheckpointPosterRuntime, CheckpointOracleCursor };
module CheckpointPosterLostAckBrokenModule = { CheckpointPosterLostAckBrokenMain, CheckpointPosterRuntime, CheckpointOracleCursor };

test CheckpointPosterDelivery [main = CheckpointPosterMain]:
    assert CheckpointPosterMonitor in CheckpointPosterModule;

// Fixed behaviour (phase 2, M1): positive.
test CheckpointPosterLostPostRecovers [main = CheckpointPosterLostPostMain]:
    assert CheckpointPosterMonitor in CheckpointPosterLostPostModule;

test CheckpointPosterLostAckRecovers [main = CheckpointPosterLostAckMain]:
    assert CheckpointPosterMonitor in CheckpointPosterLostAckModule;

// Audited behaviour (were OpenFinding*): must find the bug.
test BrokenPosterLostPostStall [main = CheckpointPosterLostPostBrokenMain]:
    assert CheckpointPosterMonitor in CheckpointPosterLostPostBrokenModule;

test BrokenPosterLostAckNoProver [main = CheckpointPosterLostAckBrokenMain]:
    assert CheckpointPosterMonitor in CheckpointPosterLostAckBrokenModule;
