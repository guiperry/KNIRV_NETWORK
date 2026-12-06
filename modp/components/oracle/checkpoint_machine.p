// checkpoint_machine.p - Oracle checkpoint admission / attestation / finality
// / window-miss protocol, AS IMPLEMENTED (audited 2026-12-03 against
// packages/KNIRVORACLE/internal/oracle/{checkpoint_store.go,finality.go},
// registry/registry.go and routes/routes.go).
//
// Differences from the earlier merkle-math.md model, now reflected here:
//   - records are keyed by (chain, start height); admission enforces
//     start == LastHeight+1 (VerifyCheckpointQuorum), not a duplicate-id check;
//   - the proof window is wall-clock (FinalBy), so expiry is a nondeterministic
//     environment event, not an Oracle height tick;
//   - finality comes from accumulated verifier attestations
//     (SubmitProofAttestation) or a one-shot FinalityRecord (SubmitFinality),
//     both reachable by any caller (no route auth);
//   - the first proof seen is pinned BEFORE the per-verifier dedup;
//   - AttestationMessage(leaf, leafHash, approved) does not bind the proof;
//   - a failed proof check rejects the checkpoint AND slashes the chain bond;
//   - an open authority violation blocks finality and is never cleared;
//   - SubmitRollup -> ProjectRollup overwrites records[(chain,start)] with a
//     provisional projection that sweepExpired later rejects (and slashes).
//
// Phase 2 (2026-12-03): the machine takes cfg.fixed. fixed=false keeps the
// audited behaviour above (Broken* tests reproduce H1/H2/H3/M2); fixed=true
// models the fixed code:
//   - H1: dedup and signature first; a proof is pinned only if it passes the
//     cheap verifier; a failed proof leaves the checkpoint provisional (no
//     reject, no slash);
//   - H2: rollup projections live in their own keyspace and are never swept;
//   - H3: only open violations block finality, the sweeper skips a blocked
//     chain, and eCpResolveViolation clears it;
//   - M2: finality requires a final predecessor; a successor with a quorum is
//     promoted when its predecessor finalizes; a window miss cascades to
//     provisional descendants (no slash) and rewinds the cursor.
//
// Slots are small ints (start heights 1..N for one chain). Proofs: 0 none,
// 1 good, 2 bad. Status: 0 none, 1 provisional, 2 final, 3 rejected.

event eCpAdmit: (caller: machine);
event eCpAdmitted: (slot: int);
event eCpAdmissionRejected: (slot: int);
event eCpAttest: (slot: int, verifier: int, proof: int, caller: machine);
event eCpOneShot: (slot: int, attestations: set[int], proof: int, caller: machine);
event eCpProjectRollup: (slot: int);
event eCpExpire: (slot: int);
event eCpRecordViolation;
event eCpResolveViolation;
event eCpReadPending: (slot: int, caller: machine);
event eCpPending: (slot: int, attestations: set[int]);
event eCpResult: (slot: int, status: int);

// Monitor-only observations.
event eCpStatusChanged: (slot: int, oldStatus: int, newStatus: int, fromRollup: bool, predStatus: int);
event eCpSlashed: (slot: int, reason: string, fromRollup: bool, validCheckpoint: bool, blockedByViolation: bool);

machine CheckpointMachine {
    var cursor: int;
    var quorum: int;
    var status: map[int, int];
    var rollup: map[int, bool];
    var pendAtt: map[int, set[int]];
    var pendProof: map[int, int];
    var violation: bool;
    var slot: int;
    var pp: int;
    var fixed: bool;
    var projections: set[int];
    var k: int;

    start state Init {
        entry (cfg: (quorum: int, fixed: bool)) {
            cursor = 0;
            quorum = cfg.quorum;
            fixed = cfg.fixed;
            violation = false;
            goto Active;
        }
    }

    fun statusOf(s: int): int {
        if (s in status) { return status[s]; }
        return 0;
    }

    // M2 (fixed): a finalization needs a final predecessor (or slot 1).
    fun predFinal(s: int): bool {
        if (s == 1) { return true; }
        return statusOf(s - 1) == 2;
    }

    // M2 (fixed): promote the successor if it already holds a quorum.
    fun promote(s: int) {
        var n: int;
        n = s + 1;
        while (n in status && canFinalize(n, pendAtt[n]) && pendProof[n] != 2) {
            setStatus(n, 2);
            n = n + 1;
        }
    }

    fun setStatus(s: int, newStatus: int) {
        var old: int;
        old = 0;
        if (s in status) {
            old = status[s];
        }
        status[s] = newStatus;
        announce eCpStatusChanged, (slot = s, oldStatus = old, newStatus = newStatus, fromRollup = rollup[s], predStatus = statusOf(s - 1));
    }

    // The honest chain in every workload only posts valid checkpoints, so a
    // slash records validCheckpoint = true unless the record is a projection.
    fun slash(s: int, reason: string) {
        announce eCpSlashed, (slot = s, reason = reason, fromRollup = rollup[s],
            validCheckpoint = true, blockedByViolation = violation);
    }

    fun canFinalize(s: int, atts: set[int]): bool {
        if (!(s in status)) { return false; }
        if (status[s] != 1 || rollup[s] || violation) { return false; }
        if (fixed && !predFinal(s)) { return false; }
        return sizeof(atts) >= quorum;
    }

    // SubmitFinality body after the guards: verifyTransitionProof.
    fun finalizeWith(s: int, proof: int) {
        if (proof == 2) {
            if (!fixed) {
                slash(s, "proof-fail");
                setStatus(s, 3);
            }
            // fixed (H1): refused, checkpoint stays provisional.
        } else {
            setStatus(s, 2);
            if (fixed) { promote(s); }
        }
    }

    state Active {
        on eCpAdmit do (p: (caller: machine)) {
            slot = cursor + 1;
            if (fixed && statusOf(slot) != 0 && statusOf(slot) != 3) {
                // Only a rejected record may be replaced.
                send p.caller, eCpAdmissionRejected, (slot = slot,);
                return;
            }
            cursor = slot;
            rollup[slot] = false;
            pendAtt[slot] = default(set[int]);
            pendProof[slot] = 0;
            setStatus(slot, 1);
            send p.caller, eCpAdmitted, (slot = slot,);
        }

        on eCpProjectRollup do (p: (slot: int)) {
            if (fixed) {
                // H2: separate keyspace; never touches the signed record.
                projections += (p.slot);
                return;
            }
            // No existence or status check in ProjectRollup.
            rollup[p.slot] = true;
            pendAtt[p.slot] = default(set[int]);
            pendProof[p.slot] = 0;
            setStatus(p.slot, 1);
        }

        on eCpAttest do (p: (slot: int, verifier: int, proof: int, caller: machine)) {
            if (!(p.slot in status) || status[p.slot] != 1 || rollup[p.slot]) {
                send p.caller, eCpResult, (slot = p.slot, status = -1);
                return;
            }
            if (fixed) {
                // H1: dedup first, then pin only a proof that verifies.
                if (p.verifier in pendAtt[p.slot]) {
                    send p.caller, eCpResult, (slot = p.slot, status = status[p.slot]);
                    return;
                }
                if (p.proof != 0) {
                    if ((pendProof[p.slot] != 0 && pendProof[p.slot] != p.proof) || p.proof == 2) {
                        send p.caller, eCpResult, (slot = p.slot, status = -1);
                        return;
                    }
                    pendProof[p.slot] = p.proof;
                }
            }
            if (!fixed && p.proof != 0) {
                if (pendProof[p.slot] != 0 && pendProof[p.slot] != p.proof) {
                    send p.caller, eCpResult, (slot = p.slot, status = -1);
                    return;
                }
                // Pinned before the dedup check below.
                pendProof[p.slot] = p.proof;
            }
            if (p.verifier in pendAtt[p.slot]) {
                send p.caller, eCpResult, (slot = p.slot, status = status[p.slot]);
                return;
            }
            pendAtt[p.slot] += (p.verifier);
            if (canFinalize(p.slot, pendAtt[p.slot])) {
                pp = pendProof[p.slot];
                finalizeWith(p.slot, pp);
            }
            send p.caller, eCpResult, (slot = p.slot, status = status[p.slot]);
        }

        on eCpOneShot do (p: (slot: int, attestations: set[int], proof: int, caller: machine)) {
            if (canFinalize(p.slot, p.attestations)) {
                finalizeWith(p.slot, p.proof);
            }
            send p.caller, eCpResult, (slot = p.slot, status = status[p.slot]);
        }

        on eCpReadPending do (p: (slot: int, caller: machine)) {
            // GET /oracle/v3/checkpoints/<chain> returns pending_attestations.
            if (p.slot in pendAtt) {
                send p.caller, eCpPending, (slot = p.slot, attestations = pendAtt[p.slot]);
            } else {
                send p.caller, eCpPending, (slot = p.slot, attestations = default(set[int]));
            }
        }

        on eCpExpire do (p: (slot: int)) {
            if (fixed) {
                // H3: paused while finality is refused; H2: projections are
                // never in `status`; M2: cascade + rewind.
                if (violation || statusOf(p.slot) != 1) { return; }
                slash(p.slot, "window-miss");
                setStatus(p.slot, 3);
                k = p.slot + 1;
                while (k <= cursor) {
                    if (statusOf(k) == 1) { setStatus(k, 3); }
                    k = k + 1;
                }
                cursor = p.slot - 1;
                return;
            }
            // sweepExpired: every provisional record past FinalBy, projections included.
            if (p.slot in status && status[p.slot] == 1) {
                slash(p.slot, "window-miss");
                setStatus(p.slot, 3);
            }
        }

        on eCpRecordViolation do {
            violation = true;
        }

        on eCpResolveViolation do {
            // H3 (fixed): operator resolution; the window restarts (off-model).
            if (fixed) { violation = false; }
        }
    }
}

// Safety properties the protocol is supposed to provide. Re-derived from
// announced events only.
spec CheckpointSafetyMonitor observes eCpStatusChanged, eCpSlashed {
    var everFinal: set[int];

    start state Monitoring {
        on eCpStatusChanged do (c: (slot: int, oldStatus: int, newStatus: int, fromRollup: bool, predStatus: int)) {
            assert !(c.slot in everFinal), "a final checkpoint never changes status (finality is irreversible)";
            if (c.newStatus == 2) {
                assert c.slot == 1 || c.predStatus != 3, "a checkpoint never finalizes on top of a rejected predecessor";
                everFinal += (c.slot);
            }
        }

        on eCpSlashed do (s: (slot: int, reason: string, fromRollup: bool, validCheckpoint: bool, blockedByViolation: bool)) {
            assert !(s.reason == "proof-fail" && s.validCheckpoint), "a valid, quorum-approved checkpoint is never slashed for a failed proof";
            assert !s.fromRollup, "a legacy rollup projection never costs the chain bond";
            assert !(s.reason == "window-miss" && s.blockedByViolation), "no window-miss slash while the Oracle itself refuses finality";
        }
    }
}

// Honest happy path: admit, three verifiers attest with a good proof,
// finalize; admit a second checkpoint, let it expire; a finality attempt
// on the rejected record is refused.
machine CheckpointProtocolDriver {
    var cp: machine;

    start state Init {
        entry (cfg: (fixed: bool)) {
            cp = new CheckpointMachine((quorum = 2, fixed = cfg.fixed));
            send cp, eCpAdmit, (caller = this,);
            goto AwaitFirst;
        }
    }

    state AwaitFirst {
        on eCpAdmitted do (a: (slot: int)) {
            send cp, eCpAttest, (slot = a.slot, verifier = 1, proof = 1, caller = this);
            send cp, eCpAttest, (slot = a.slot, verifier = 2, proof = 1, caller = this);
            send cp, eCpAttest, (slot = a.slot, verifier = 3, proof = 1, caller = this);
            goto AwaitFinal;
        }
    }

    state AwaitFinal {
        on eCpResult do (r: (slot: int, status: int)) {
            if (r.status == 2) {
                send cp, eCpAdmit, (caller = this,);
                goto AwaitSecond;
            }
        }
    }

    state AwaitSecond {
        ignore eCpResult;
        on eCpAdmitted do (a: (slot: int)) {
            send cp, eCpExpire, (slot = a.slot,);
            send cp, eCpOneShot, (slot = a.slot, attestations = default(set[int]), proof = 1, caller = this);
            goto Done;
        }
    }

    state Done {
        ignore eCpResult, eCpAdmitted;
    }
}

// H1: a third party replays a public attestation with a junk proof. Audited
// code: it is pinned before the dedup, and the honest quorum then rejects and
// slashes the valid checkpoint. Fixed: the replay is a no-op.
machine CheckpointProofGriefDriver {
    var cp: machine;
    var s: int;

    start state Init {
        entry (cfg: (fixed: bool)) {
            cp = new CheckpointMachine((quorum = 2, fixed = cfg.fixed));
            send cp, eCpAdmit, (caller = this,);
            goto AwaitAdmitted;
        }
    }

    state AwaitAdmitted {
        on eCpAdmitted do (a: (slot: int)) {
            s = a.slot;
            send cp, eCpAttest, (slot = s, verifier = 1, proof = 0, caller = this);
            send cp, eCpReadPending, (slot = s, caller = this);
            goto Replay;
        }
    }

    state Replay {
        ignore eCpResult;
        on eCpPending do (p: (slot: int, attestations: set[int])) {
            if (1 in p.attestations) {
                send cp, eCpAttest, (slot = s, verifier = 1, proof = 2, caller = this);
                send cp, eCpOneShot, (slot = s, attestations = p.attestations, proof = 2, caller = this);
            }
            send cp, eCpAttest, (slot = s, verifier = 2, proof = 0, caller = this);
            goto Done;
        }
    }

    state Done {
        ignore eCpResult, eCpPending;
    }
}

// H2: a legacy rollup covering an already-final range. Audited code: it
// overwrites the record, the projection expires and slashes the chain.
machine CheckpointRollupOverwriteDriver {
    var cp: machine;

    start state Init {
        entry (cfg: (fixed: bool)) {
            cp = new CheckpointMachine((quorum = 2, fixed = cfg.fixed));
            send cp, eCpAdmit, (caller = this,);
            goto AwaitAdmitted;
        }
    }

    state AwaitAdmitted {
        on eCpAdmitted do (a: (slot: int)) {
            send cp, eCpAttest, (slot = a.slot, verifier = 1, proof = 1, caller = this);
            send cp, eCpAttest, (slot = a.slot, verifier = 2, proof = 1, caller = this);
            send cp, eCpProjectRollup, (slot = a.slot,);
            send cp, eCpExpire, (slot = a.slot,);
            goto Done;
        }
    }

    state Done {
        ignore eCpResult;
    }
}

// H3: an authority violation blocks finality. Audited code: every later
// checkpoint can only expire and be slashed. Fixed: expiry is paused, and
// after resolution the checkpoint finalizes.
machine CheckpointViolationCascadeDriver {
    var cp: machine;
    var fixed: bool;
    var atts: set[int];

    start state Init {
        entry (cfg: (fixed: bool)) {
            fixed = cfg.fixed;
            cp = new CheckpointMachine((quorum = 2, fixed = cfg.fixed));
            send cp, eCpRecordViolation;
            send cp, eCpAdmit, (caller = this,);
            goto AwaitAdmitted;
        }
    }

    state AwaitAdmitted {
        on eCpAdmitted do (a: (slot: int)) {
            send cp, eCpAttest, (slot = a.slot, verifier = 1, proof = 1, caller = this);
            send cp, eCpAttest, (slot = a.slot, verifier = 2, proof = 1, caller = this);
            send cp, eCpExpire, (slot = a.slot,);
            if (fixed) {
                send cp, eCpResolveViolation;
                atts += (1);
                atts += (2);
                send cp, eCpOneShot, (slot = a.slot, attestations = atts, proof = 1, caller = this);
            }
            goto Done;
        }
    }

    state Done {
        ignore eCpResult;
    }
}

// M2: w1 and w2 admitted, w1 misses its window. Audited code: w2 can still
// finalize on top of the rejected w1. Fixed: w2 is cascade-rejected without a
// slash and the cursor rewinds, so the chain re-posts w1.
machine CheckpointRejectedPredecessorDriver {
    var cp: machine;
    var n: int;
    var atts: set[int];

    start state Init {
        entry (cfg: (fixed: bool)) {
            cp = new CheckpointMachine((quorum = 2, fixed = cfg.fixed));
            atts += (1);
            atts += (2);
            send cp, eCpAdmit, (caller = this,);
            send cp, eCpAdmit, (caller = this,);
            goto AwaitAdmitted;
        }
    }

    state AwaitAdmitted {
        ignore eCpResult;
        on eCpAdmitted do (a: (slot: int)) {
            n = n + 1;
            if (n == 2) {
                send cp, eCpExpire, (slot = 1,);
                send cp, eCpOneShot, (slot = 2, attestations = atts, proof = 1, caller = this);
                send cp, eCpAdmit, (caller = this,);
                goto Done;
            }
        }
    }

    state Done {
        ignore eCpResult, eCpAdmitted, eCpAdmissionRejected;
    }
}

// M2 (fixed only): a successor that reaches its quorum first is deferred and
// promoted when the predecessor finalizes, in any interleaving.
machine CheckpointOrderedFinalityDriver {
    var cp: machine;
    var n: int;

    start state Init {
        entry {
            cp = new CheckpointMachine((quorum = 2, fixed = true));
            send cp, eCpAdmit, (caller = this,);
            send cp, eCpAdmit, (caller = this,);
            goto AwaitAdmitted;
        }
    }

    state AwaitAdmitted {
        ignore eCpResult;
        on eCpAdmitted do (a: (slot: int)) {
            n = n + 1;
            if (n == 2) {
                if (choose(2) == 0) {
                    send cp, eCpAttest, (slot = 2, verifier = 1, proof = 1, caller = this);
                    send cp, eCpAttest, (slot = 2, verifier = 2, proof = 1, caller = this);
                }
                send cp, eCpAttest, (slot = 1, verifier = 1, proof = 1, caller = this);
                send cp, eCpAttest, (slot = 1, verifier = 2, proof = 1, caller = this);
                send cp, eCpAttest, (slot = 2, verifier = 1, proof = 1, caller = this);
                send cp, eCpAttest, (slot = 2, verifier = 2, proof = 1, caller = this);
                send cp, eCpReadPending, (slot = 2, caller = this);
                goto Done;
            }
        }
    }

    state Done {
        ignore eCpResult, eCpPending;
    }
}

machine CheckpointProtocolMain { start state Init { entry { new CheckpointProtocolDriver((fixed = true,)); } } }
machine CheckpointProtocolPrefixMain { start state Init { entry { new CheckpointProtocolDriver((fixed = false,)); } } }
machine CheckpointProofGriefFixedMain { start state Init { entry { new CheckpointProofGriefDriver((fixed = true,)); } } }
machine CheckpointProofGriefBrokenMain { start state Init { entry { new CheckpointProofGriefDriver((fixed = false,)); } } }
machine CheckpointRollupOverwriteFixedMain { start state Init { entry { new CheckpointRollupOverwriteDriver((fixed = true,)); } } }
machine CheckpointRollupOverwriteBrokenMain { start state Init { entry { new CheckpointRollupOverwriteDriver((fixed = false,)); } } }
machine CheckpointViolationCascadeFixedMain { start state Init { entry { new CheckpointViolationCascadeDriver((fixed = true,)); } } }
machine CheckpointViolationCascadeBrokenMain { start state Init { entry { new CheckpointViolationCascadeDriver((fixed = false,)); } } }
machine CheckpointRejectedPredecessorFixedMain { start state Init { entry { new CheckpointRejectedPredecessorDriver((fixed = true,)); } } }
machine CheckpointRejectedPredecessorBrokenMain { start state Init { entry { new CheckpointRejectedPredecessorDriver((fixed = false,)); } } }

module CheckpointProtocolModule = { CheckpointProtocolMain, CheckpointProtocolDriver, CheckpointMachine };
module CheckpointProofGriefFixedModule = { CheckpointProofGriefFixedMain, CheckpointProofGriefDriver, CheckpointMachine };
module CheckpointProofGriefBrokenModule = { CheckpointProofGriefBrokenMain, CheckpointProofGriefDriver, CheckpointMachine };
module CheckpointRollupOverwriteFixedModule = { CheckpointRollupOverwriteFixedMain, CheckpointRollupOverwriteDriver, CheckpointMachine };
module CheckpointRollupOverwriteBrokenModule = { CheckpointRollupOverwriteBrokenMain, CheckpointRollupOverwriteDriver, CheckpointMachine };
module CheckpointViolationCascadeFixedModule = { CheckpointViolationCascadeFixedMain, CheckpointViolationCascadeDriver, CheckpointMachine };
module CheckpointViolationCascadeBrokenModule = { CheckpointViolationCascadeBrokenMain, CheckpointViolationCascadeDriver, CheckpointMachine };
module CheckpointRejectedPredecessorFixedModule = { CheckpointRejectedPredecessorFixedMain, CheckpointRejectedPredecessorDriver, CheckpointMachine };
module CheckpointRejectedPredecessorBrokenModule = { CheckpointRejectedPredecessorBrokenMain, CheckpointRejectedPredecessorDriver, CheckpointMachine };
module CheckpointOrderedFinalityModule = { CheckpointOrderedFinalityDriver, CheckpointMachine };

test CheckpointFinalityProtocol [main = CheckpointProtocolMain]:
    assert CheckpointSafetyMonitor in CheckpointProtocolModule;

// Fixed behaviour (phase 2): positive tests, expected to find 0 bugs.
test CheckpointProofGriefFixed [main = CheckpointProofGriefFixedMain]:
    assert CheckpointSafetyMonitor in CheckpointProofGriefFixedModule;

test CheckpointRollupOverwriteFixed [main = CheckpointRollupOverwriteFixedMain]:
    assert CheckpointSafetyMonitor in CheckpointRollupOverwriteFixedModule;

test CheckpointViolationCascadeFixed [main = CheckpointViolationCascadeFixedMain]:
    assert CheckpointSafetyMonitor in CheckpointViolationCascadeFixedModule;

test CheckpointRejectedPredecessorFixed [main = CheckpointRejectedPredecessorFixedMain]:
    assert CheckpointSafetyMonitor in CheckpointRejectedPredecessorFixedModule;

test CheckpointOrderedFinality [main = CheckpointOrderedFinalityDriver]:
    assert CheckpointSafetyMonitor in CheckpointOrderedFinalityModule;

// Audited (pre-fix) behaviour, kept as negative tests: each must find its bug.
// These were OpenFinding* before the phase-2 fixes.
test BrokenCheckpointProofGrief [main = CheckpointProofGriefBrokenMain]:
    assert CheckpointSafetyMonitor in CheckpointProofGriefBrokenModule;

test BrokenCheckpointRollupOverwrite [main = CheckpointRollupOverwriteBrokenMain]:
    assert CheckpointSafetyMonitor in CheckpointRollupOverwriteBrokenModule;

test BrokenCheckpointViolationCascade [main = CheckpointViolationCascadeBrokenMain]:
    assert CheckpointSafetyMonitor in CheckpointViolationCascadeBrokenModule;

test BrokenCheckpointRejectedPredecessor [main = CheckpointRejectedPredecessorBrokenMain]:
    assert CheckpointSafetyMonitor in CheckpointRejectedPredecessorBrokenModule;
