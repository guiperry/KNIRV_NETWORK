// replication_machine.p - standby follower invariants for
// ORACLE_REPLICATION_SPEC.md section 9.
//
// The machine models the decision half of a follower: a head is observed, then
// either applied (the next link in the chain), ignored, or it diverges. Leaf
// and state-log verification happen in the Oracle; what is modelled here is the
// ordering rule that must hold before any of that data is written.
//
// Audited 2026-12-03 against packages/KNIRVORACLE/internal/oracle/replica/
// follower.go: applyHead also calls markDiverged when a correctly signed head
// arrives with UNSIGNED data (MMR leaves, state pages, registry, checkpoints,
// aux) that does not match the hashes in that head. That is a source fault,
// not a fork, but the follower treats it as absorbing divergence and
// SyncSources stops trying further sources. eSourceDataMismatch models it.
//
// Phase 2 (FINDINGS M4): cfg.fixedSourceFault=true models the fix: such a
// mismatch is a recoverable source fault (ErrSourceFault wraps ErrGap), the
// head is not applied, and the follower stays healthy.

event eHeadObserved: (headSeq: int, mmrSize: int, prevOk: bool, extendsMmr: bool);
event eHeadApplied: (headSeq: int, mmrSize: int, observedMax: int);
event eReplicationRejected: (headSeq: int);
event eReplicationDiverged: (headSeq: int);
event ePromote: (headSeq: int);
event ePromoted: (headSeq: int);
event ePromotionRefused: (headSeq: int);
event eDivergenceCleared: (headSeq: int);
event eReplicaScoreRequest: (paused: bool, lag: int, maxLag: int);
event eReplicaScored: (paused: bool, diverged: bool, eligible: bool);
event eSourceDataMismatch: (headSeq: int);
event eReplicationDivergedBySource: (headSeq: int);

machine ReplicationMachine {
    var appliedSeq: int;
    var appliedMmr: int;
    var observedMax: int;
    var diverged: bool;
    // allowBadApply=true is the deliberately broken variant: it applies a head
    // that does not extend the local MMR. Only the negative test uses it.
    var allowBadApply: bool;
    var fixedSourceFault: bool;

    start state Init {
        entry (cfg: (allowBadApply: bool, fixedSourceFault: bool)) {
            fixedSourceFault = cfg.fixedSourceFault;
            appliedSeq = 0;
            appliedMmr = 0;
            observedMax = 0;
            diverged = false;
            allowBadApply = cfg.allowBadApply;
            goto Following;
        }
    }

    state Following {
        on eHeadObserved do (h: (headSeq: int, mmrSize: int, prevOk: bool, extendsMmr: bool)) {
            if (h.headSeq > observedMax) {
                observedMax = h.headSeq;
            }
            if (diverged) {
                announce eReplicationRejected, (headSeq = h.headSeq,);
                return;
            }
            // A gap is recoverable off-model (page heads?after_seq); a broken
            // link is not.
            if (!h.prevOk) {
                diverged = true;
                announce eReplicationDiverged, (headSeq = h.headSeq,);
                return;
            }
            if (!h.extendsMmr && !allowBadApply) {
                diverged = true;
                announce eReplicationDiverged, (headSeq = h.headSeq,);
                return;
            }
            if (h.headSeq != appliedSeq + 1) {
                announce eReplicationRejected, (headSeq = h.headSeq,);
                return;
            }
            appliedSeq = h.headSeq;
            appliedMmr = h.mmrSize;
            announce eHeadApplied, (headSeq = appliedSeq, mmrSize = appliedMmr, observedMax = observedMax);
        }

        on eSourceDataMismatch do (m: (headSeq: int)) {
            // follower.go applyHead: leaves/state/registry/aux mismatch -> markDiverged.
            if (diverged || fixedSourceFault) {
                announce eReplicationRejected, (headSeq = m.headSeq,);
                return;
            }
            diverged = true;
            announce eReplicationDiverged, (headSeq = m.headSeq,);
            announce eReplicationDivergedBySource, (headSeq = m.headSeq,);
        }

        on ePromote do (p: (headSeq: int)) {
            if (diverged || p.headSeq > appliedSeq) {
                announce ePromotionRefused, (headSeq = p.headSeq,);
                return;
            }
            announce ePromoted, (headSeq = p.headSeq,);
        }

        on eReplicaScoreRequest do (r: (paused: bool, lag: int, maxLag: int)) {
            announce eReplicaScored, (paused = r.paused, diverged = diverged,
                eligible = !r.paused && !diverged && r.maxLag > 0 && r.lag < r.maxLag);
        }

        on eDivergenceCleared do (c: (headSeq: int)) {
            // Absorbing until an operator or governance action clears it.
            diverged = false;
            announce eDivergenceCleared, (headSeq = c.headSeq,);
        }
    }
}

// The monitor does not trust the machine: it re-derives the invariants from
// announced events alone.
spec ReplicationMonitor observes eHeadApplied, ePromoted, eReplicationDiverged, eDivergenceCleared, eReplicaScored {
    var appliedSeq: int;
    var appliedMmr: int;
    var diverged: bool;

    start state Monitoring {
        entry {
            appliedSeq = 0;
            appliedMmr = 0;
            diverged = false;
        }

        on eHeadApplied do (h: (headSeq: int, mmrSize: int, observedMax: int)) {
            assert h.headSeq == appliedSeq + 1, "applied heads must be exactly the next link";
            assert h.headSeq <= h.observedMax, "a standby never applies a head it did not observe";
            assert h.mmrSize >= appliedMmr, "an applied head must extend, never shrink, the MMR";
            appliedSeq = h.headSeq;
            appliedMmr = h.mmrSize;
        }

        on ePromoted do (p: (headSeq: int)) {
            assert !diverged, "a diverged standby must never be promoted";
            assert p.headSeq <= appliedSeq, "promotion requires an applied head at or beyond the vote point";
        }

        on eReplicationDiverged do (d: (headSeq: int)) {
            diverged = true;
        }

        on eDivergenceCleared do (c: (headSeq: int)) {
            diverged = false;
        }

        on eReplicaScored do (s: (paused: bool, diverged: bool, eligible: bool)) {
            assert !s.eligible || (!s.paused && !s.diverged), "paused or divergent replicas are ineligible";
        }
    }
}

// Divergence is absorbing and needs an operator; it must require evidence of
// a fork (two conflicting signed heads, or a signed head that does not link),
// never a mirror that served bad unsigned data.
spec ReplicationSourceFaultMonitor observes eReplicationDivergedBySource {
    start state Monitoring {
        on eReplicationDivergedBySource do (d: (headSeq: int)) {
            assert false, "a source data fault (signed head, mismatched unsigned data) must not put the standby in absorbing divergence";
        }
    }
}

machine ReplicationWorkload {
    var follower: machine;
    var nextSeq: int;
    var mmr: int;
    var i: int;
    var broken: bool;
    var sourceFault: bool;

    start state Init {
        entry (cfg: (allowBadApply: bool, sourceFault: bool, fixed: bool)) {
            broken = cfg.allowBadApply;
            sourceFault = cfg.sourceFault;
            follower = new ReplicationMachine((allowBadApply = cfg.allowBadApply, fixedSourceFault = cfg.fixed));
            nextSeq = 1;
            mmr = 10;
            i = 0;
            while (i < 6) {
                mmr = mmr + 3;
                if (sourceFault && i == 2) {
                    // A mirror serves the correctly signed head with corrupt leaves.
                    send follower, eSourceDataMismatch, (headSeq = nextSeq,);
                }
                send follower, eHeadObserved, (headSeq = nextSeq, mmrSize = mmr, prevOk = true, extendsMmr = true);
                if (broken && choose(2) == 0) {
                    // A non-extending head: the broken machine applies it.
                    send follower, eHeadObserved, (headSeq = nextSeq + 1, mmrSize = mmr - 1, prevOk = true, extendsMmr = false);
                    nextSeq = nextSeq + 2;
                } else {
                    nextSeq = nextSeq + 1;
                }
                i = i + 1;
            }
            send follower, eReplicaScoreRequest, (paused = true, lag = 0, maxLag = 10);
            send follower, eReplicaScoreRequest, (paused = false, lag = 2, maxLag = 10);
            send follower, ePromote, (headSeq = nextSeq - 1,);
        }
    }
}

machine ReplicationMain {
    start state Init {
        entry {
            new ReplicationWorkload((allowBadApply = false, sourceFault = false, fixed = true));
        }
    }
}

machine ReplicationBugMain {
    start state Init {
        entry {
            new ReplicationWorkload((allowBadApply = true, sourceFault = false, fixed = true));
        }
    }
}

machine ReplicationSourceFaultMain {
    start state Init {
        entry {
            new ReplicationWorkload((allowBadApply = false, sourceFault = true, fixed = true));
        }
    }
}

machine ReplicationSourceFaultBrokenMain {
    start state Init {
        entry {
            new ReplicationWorkload((allowBadApply = false, sourceFault = true, fixed = false));
        }
    }
}

module ReplicationModule = { ReplicationMain, ReplicationWorkload, ReplicationMachine };
module ReplicationBugModule = { ReplicationBugMain, ReplicationWorkload, ReplicationMachine };
module ReplicationSourceFaultModule = { ReplicationSourceFaultMain, ReplicationWorkload, ReplicationMachine };
module ReplicationSourceFaultBrokenModule = { ReplicationSourceFaultBrokenMain, ReplicationWorkload, ReplicationMachine };

test ReplicationFollower [main = ReplicationMain]:
    assert ReplicationMonitor, ReplicationSourceFaultMonitor in ReplicationModule;

// Expected to FAIL (Broken* so the positive prefix never runs it): proves the
// monitor catches an applied non-extending head.
test BrokenReplicationNonExtendingApply [main = ReplicationBugMain]:
    assert ReplicationMonitor in ReplicationBugModule;

// Fixed (phase 2, M4): one bad mirror response is a recoverable source fault;
// the standby keeps following the honest heads.
test ReplicationSourceFaultRecovers [main = ReplicationSourceFaultMain]:
    assert ReplicationMonitor, ReplicationSourceFaultMonitor in ReplicationSourceFaultModule;

// Audited behaviour (was OpenFindingReplicationSourceFault): must find the bug.
test BrokenReplicationSourceFault [main = ReplicationSourceFaultBrokenMain]:
    assert ReplicationSourceFaultMonitor in ReplicationSourceFaultBrokenModule;
