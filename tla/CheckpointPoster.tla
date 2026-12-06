-------------------------- MODULE CheckpointPoster --------------------------
(***************************************************************************)
(* KNIRVCHAIN checkpoint builder -> poster -> Oracle admission cursor.     *)
(*                                                                         *)
(* Code:                                                                    *)
(*   packages/KNIRVCHAIN/internal/checkpoint/builder.go  OnNewBlock,       *)
(*       Finalize (advances lastEnd BEFORE the post)                       *)
(*   packages/KNIRVCHAIN/internal/checkpoint/runtime.go  process,          *)
(*       proveAndVerify                                                    *)
(*   packages/KNIRVCHAIN/internal/checkpoint/poster.go   PostCheckpoint,   *)
(*       postJSON (retries 5xx/timeouts across transports, non-idempotent) *)
(*   packages/KNIRVORACLE/internal/oracle/registry/registry.go             *)
(*       VerifyCheckpointQuorum (start must equal LastHeight+1)            *)
(*                                                                         *)
(* Fixed = FALSE: audited code (finding M1): a failed post is dropped,     *)
(* the builder has already moved on, and a lost ack leaves an admitted     *)
(* checkpoint with no prover.                                              *)
(* Fixed = TRUE: phase-2 fix.  The runtime keeps the unacknowledged        *)
(* checkpoint pending and re-posts it on the next block before building    *)
(* anything new.  A "non-contiguous" refusal is reconciled against the     *)
(* Oracle's records: if the Oracle already holds this checkpoint it is     *)
(* treated as delivered and the prover starts; if the Oracle cursor is     *)
(* behind (it rewound after a rejection) the builder rewinds to it.        *)
(* Assumption: the proof window is much longer than the retry interval,    *)
(* so a checkpoint the poster still owns does not expire before it is      *)
(* reconciled (Expire excludes the pending checkpoint).                    *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS N, FaultsEnabled, Fixed

Idx == 1..N

VARIABLES
    lastEnd,      \* builder continuity cursor (persisted)
    oracleCursor, \* Oracle registry LastHeight
    pending,      \* checkpoint whose post is in progress (0 = none)
    postStatus,   \* poster LevelDB submit status per checkpoint
    prover,       \* checkpoints for which proveAndVerify was started
    oracle        \* Oracle record status per checkpoint

vars == <<lastEnd, oracleCursor, pending, postStatus, prover, oracle>>

TypeOK ==
    /\ lastEnd \in 0..N /\ oracleCursor \in 0..N /\ pending \in 0..N
    /\ postStatus \in [Idx -> {"", "pending", "submitted", "failed"}]
    /\ prover \subseteq Idx
    /\ oracle \in [Idx -> {"none", "prov", "final", "rej"}]

Init ==
    /\ lastEnd = 0 /\ oracleCursor = 0 /\ pending = 0
    /\ postStatus = [i \in Idx |-> ""]
    /\ prover = {}
    /\ oracle = [i \in Idx |-> "none"]

\* runtime.process: builder.OnNewBlock + Finalize (lastEnd advances), then post.
Build ==
    /\ pending = 0 /\ lastEnd < N
    /\ lastEnd' = lastEnd + 1
    /\ pending' = lastEnd + 1
    /\ postStatus' = [postStatus EXCEPT ![lastEnd + 1] = "pending"]
    /\ UNCHANGED <<oracleCursor, prover, oracle>>

Admissible(k) == k = oracleCursor + 1

\* After a failure the audited runtime drops the checkpoint; the fixed one
\* keeps it pending for the next block's retry.
AfterFailure == IF Fixed THEN pending ELSE 0

\* The post reaches the Oracle and the 2xx reaches the poster.
PostOk ==
    /\ pending /= 0 /\ Admissible(pending)
    /\ oracleCursor' = pending
    /\ oracle' = [oracle EXCEPT ![pending] = "prov"]
    /\ postStatus' = [postStatus EXCEPT ![pending] = "submitted"]
    /\ prover' = prover \cup {pending}
    /\ pending' = 0
    /\ UNCHANGED lastEnd

\* Non-contiguous start -> 4xx.  Audited: non-retryable -> "failed", dropped.
\* Fixed: reconcile with the Oracle (GET checkpoints + registry cursor).
PostRejected ==
    /\ pending /= 0 /\ ~Admissible(pending)
    /\ IF ~Fixed
       THEN /\ postStatus' = [postStatus EXCEPT ![pending] = "failed"]
            /\ pending' = 0
            /\ UNCHANGED <<lastEnd, oracleCursor, prover, oracle>>
       ELSE IF oracle[pending] = "prov" \/ oracle[pending] = "final"
            THEN \* already admitted: treat as delivered, start the prover
                 /\ postStatus' = [postStatus EXCEPT ![pending] = "submitted"]
                 /\ prover' = prover \cup {pending}
                 /\ pending' = 0
                 /\ UNCHANGED <<lastEnd, oracleCursor, oracle>>
            ELSE \* Oracle cursor is behind: rewind the builder to it
                 /\ lastEnd' = oracleCursor
                 /\ pending' = 0
                 /\ postStatus' = [postStatus EXCEPT ![pending] = "failed"]
                 /\ UNCHANGED <<oracleCursor, prover, oracle>>

\* Transport failure on every attempt: nothing admitted.
PostLost ==
    /\ FaultsEnabled /\ pending /= 0
    /\ postStatus' = [postStatus EXCEPT ![pending] = "failed"]
    /\ pending' = AfterFailure
    /\ UNCHANGED <<lastEnd, oracleCursor, prover, oracle>>

\* Oracle commits, the response is lost (timeout / 5xx after commit).
PostAckLost ==
    /\ FaultsEnabled /\ pending /= 0 /\ Admissible(pending)
    /\ oracleCursor' = pending
    /\ oracle' = [oracle EXCEPT ![pending] = "prov"]
    /\ postStatus' = [postStatus EXCEPT ![pending] = "failed"]
    /\ pending' = AfterFailure
    /\ UNCHANGED <<lastEnd, prover>>

ProveAndFinalize(k) ==
    /\ k \in prover /\ oracle[k] = "prov"
    /\ oracle' = [oracle EXCEPT ![k] = "final"]
    /\ UNCHANGED <<lastEnd, oracleCursor, pending, postStatus, prover>>

\* sweepExpired (window miss -> rejection + bond slash)
Expire(k) ==
    /\ oracle[k] = "prov" /\ k \notin prover
    /\ Fixed => k /= pending
    /\ oracle' = [oracle EXCEPT ![k] = "rej"]
    /\ UNCHANGED <<lastEnd, oracleCursor, pending, postStatus, prover>>

Next ==
    \/ Build \/ PostOk \/ PostRejected \/ PostLost \/ PostAckLost
    \/ \E k \in Idx : ProveAndFinalize(k) \/ Expire(k)

Spec == Init /\ [][Next]_vars /\ WF_vars(Build) /\ WF_vars(PostOk) /\ WF_vars(PostRejected)
             /\ \A k \in Idx : WF_vars(ProveAndFinalize(k))

-----------------------------------------------------------------------------
\* The builder never runs ahead of the Oracle with no way back: a checkpoint
\* the Oracle did not admit is never left behind the builder cursor.
NoStrandedGap ==
    (pending = 0 /\ oracleCursor < lastEnd) => FALSE

\* Every checkpoint the Oracle admitted gets a prover (else it can only
\* expire), unless the poster still owns it and will reconcile it.
AdmittedHasProver == \A k \in Idx : oracle[k] /= "none" => (k \in prover \/ k = pending)

\* Liveness: every checkpoint is eventually admitted by the Oracle.
EventuallyAllAdmitted == <>(oracleCursor = N)
=============================================================================
