--------------------------- MODULE ReplicaFollower ---------------------------
(***************************************************************************)
(* KNIRVORACLE standby follower (ORACLE_REPLICATION_SPEC.md section 9).    *)
(*                                                                         *)
(* Code: packages/KNIRVORACLE/internal/oracle/replica/follower.go          *)
(*   Sync, applyHead, markDiverged, persistStatus, Open, SyncSources,      *)
(*   ClearDivergence                                                       *)
(*                                                                         *)
(* Heads are signed by the trust anchor; leaves, state pages, registry and *)
(* aux snapshots are NOT signed individually - they are checked against    *)
(* hashes in the signed head.  A mismatch therefore proves only that the   *)
(* SOURCE served bad data, not that the anchor forked.                     *)
(*                                                                         *)
(* Fixed = FALSE: audited code (findings M4, L2).                          *)
(* Fixed = TRUE: phase-2 fix.  A data mismatch under a valid signed head   *)
(* is a source error (ErrSourceFault, wraps ErrGap): the follower stays    *)
(* undiverged and tries the next source.  markDiverged returns the         *)
(* persistStatus error, and every later Sync retries the write until the   *)
(* sidecar records the divergence (statusDirty).                           *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS H, BadSourceEnabled, ForkEnabled, CrashEnabled, Fixed

VARIABLES
    applied,      \* local verified head seq
    diverged,     \* in-memory Status.Diverged
    diskDiverged, \* .status sidecar
    realFork,     \* the trust anchor really signed two heads at one seq
    paused

vars == <<applied, diverged, diskDiverged, realFork, paused>>

TypeOK == applied \in 0..H /\ diverged \in BOOLEAN /\ diskDiverged \in BOOLEAN
          /\ realFork \in BOOLEAN /\ paused \in BOOLEAN

Init == applied = 0 /\ diverged = FALSE /\ diskDiverged = FALSE /\ realFork = FALSE /\ paused = TRUE

\* Honest source, honest anchor: next head applied.
SyncGood ==
    /\ ~diverged /\ ~realFork /\ applied < H
    /\ applied' = applied + 1 /\ paused' = FALSE
    /\ UNCHANGED <<diverged, diskDiverged, realFork>>

\* A source returns a correctly signed head but corrupt leaves / state page /
\* registry / aux (bit rot, truncated page, buggy or hostile mirror).
\* applyHead -> markDiverged; persistStatus error is ignored.
SyncBadSource ==
    /\ BadSourceEnabled /\ ~diverged /\ applied < H
    /\ paused' = TRUE
    /\ IF Fixed
       THEN UNCHANGED <<diverged, diskDiverged>>      \* ErrSourceFault: try another source
       ELSE /\ diverged' = TRUE
            /\ \E ok \in BOOLEAN : diskDiverged' = (IF CrashEnabled THEN ok ELSE TRUE)
    /\ UNCHANGED <<applied, realFork>>

\* The anchor really signs a conflicting head.
Fork ==
    /\ ForkEnabled /\ ~realFork /\ applied > 0
    /\ realFork' = TRUE
    /\ UNCHANGED <<applied, diverged, diskDiverged, paused>>

\* Sync sees the conflicting signed head (same seq, different head).
DetectFork ==
    /\ realFork /\ ~diverged
    /\ diverged' = TRUE /\ paused' = TRUE
    /\ \E ok \in BOOLEAN : diskDiverged' = (IF CrashEnabled THEN ok ELSE TRUE)
    /\ UNCHANGED <<applied, realFork>>

\* Open(): status rebuilt from the mirror file, overlaid by the sidecar.
Restart ==
    /\ CrashEnabled
    /\ diverged' = diskDiverged /\ paused' = TRUE
    /\ UNCHANGED <<applied, diskDiverged, realFork>>

\* Fixed: the next Sync call retries the failed sidecar write.  The disk is
\* assumed to accept a write eventually (weak fairness on this action).
RetryPersist ==
    /\ Fixed /\ diverged /\ ~diskDiverged
    /\ diskDiverged' = TRUE
    /\ UNCHANGED <<applied, diverged, realFork, paused>>

Next == SyncGood \/ SyncBadSource \/ Fork \/ DetectFork \/ Restart \/ RetryPersist

Spec == Init /\ [][Next]_vars /\ WF_vars(RetryPersist) /\ WF_vars(DetectFork)

\* Only a real, signed fork may put the follower in the absorbing diverged
\* state (which needs an operator ClearDivergence to leave).
DivergedOnlyOnFork == diverged => realFork

\* A detected fork whose sidecar write succeeded stays detected across a
\* restart.
ForkStaysDetected == []( (realFork /\ diverged /\ diskDiverged) => [](diverged \/ ~realFork) )

\* An in-memory divergence is eventually made durable (or cleared).
DivergenceEventuallyDurable == [](diverged => <>(diskDiverged \/ ~diverged))

\* A real fork is eventually detected (again, after a restart).
ForkEventuallyDetected == [](realFork => <>diverged)
=============================================================================
