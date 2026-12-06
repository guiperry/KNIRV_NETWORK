------------------------- MODULE CheckpointFinality -------------------------
(***************************************************************************)
(* KNIRVORACLE checkpoint admission / attestation / finality / window-miss *)
(* state machine, as implemented (not as specified in merkle-math.md).     *)
(*                                                                         *)
(* Code:                                                                    *)
(*   packages/KNIRVORACLE/internal/oracle/checkpoint_store.go              *)
(*       SubmitCheckpoint, ProjectRollup                                   *)
(*   packages/KNIRVORACLE/internal/oracle/finality.go                      *)
(*       SubmitFinality, SubmitProofAttestation, sweepExpired,             *)
(*       rejectCheckpointLocked, verifyTransitionProof                     *)
(*   packages/KNIRVORACLE/internal/oracle/registry/registry.go             *)
(*       VerifyCheckpointQuorum, Advance                                   *)
(*   packages/KNIRVORACLE/internal/oracle/routes/routes.go                 *)
(*       handleSubmitFinality / handleSubmitAttestation (no caller auth)   *)
(*                                                                         *)
(* Fixed = FALSE models the code as audited on 2026-12-03 (findings H1,  *)
(* H2, H3, M2).  Fixed = TRUE models the phase-2 fixes:                    *)
(*   H1: a failed proof is refused without rejecting/slashing; dedup and   *)
(*       Oracle-side proof verification run before a proof is pinned.     *)
(*   H2: rollup projections live in their own keyspace (never expire,     *)
(*       never overwrite a checkpoint record).                            *)
(*   H3: violations can be resolved; the sweeper skips a chain while it   *)
(*       has an open violation.                                           *)
(*   M2: finality requires a FINAL predecessor (successors with a pending *)
(*       quorum are promoted when it lands); a window-miss rejection      *)
(*       cascade-rejects provisional descendants (no extra slash) and     *)
(*       rewinds the admission cursor.                                    *)
(*                                                                         *)
(* One honest chain: every checkpoint it posts is valid, every verifier    *)
(* approves it with a correct proof.  Any slash for "proof-fail" is        *)
(* therefore a griefing slash.  Time is abstracted: a provisional record   *)
(* may expire at any moment (sweepExpired is wall-clock driven).           *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS
    N,                  \* number of checkpoint slots (start heights) modelled
    Verifiers,          \* registered verifier ids
    Quorum,             \* ceil(2/3 * |Verifiers|)  (attestationQuorum)
    AttackerEnabled,    \* an unauthenticated third party may call the routes
    RollupsEnabled,     \* the chain also submits legacy rollups (SubmitRollup)
    ViolationsEnabled,  \* an authority violation may be recorded for the chain
    OneShotEnabled,     \* the poster also sends one-shot FinalityRecords (oracle.go finality tx)
    Fixed               \* TRUE = phase-2 fixed behaviour, FALSE = audited code

Idx == 1..N
Status == {"none", "prov", "final", "rej"}
Proof == {"none", "good", "bad"}

VARIABLES
    cursor,     \* registry LastHeight analogue: last admitted slot
    status,     \* records[chain/start].Status (the indexed view)
    source,     \* "" (signed checkpoint) vs "rollup:<id>" projection
    pendAtt,    \* PendingAttestations (approving verifiers)
    pendProof,  \* PendingTransitionProof (first proof pinned)
    published,  \* attestations a third party can read / replay
    inflight,   \* an honest one-shot finality tx is visible before delivery
    slashes,    \* set of slash events
    violation,  \* registry.Violations(chain) non-empty (never cleared)
    everFinal,  \* history: slots that were ever final
    rollups     \* Fixed: rollup projections, separate keyspace

vars == <<cursor, status, source, pendAtt, pendProof, published, inflight,
          slashes, violation, everFinal, rollups>>

TypeOK ==
    /\ cursor \in 0..N
    /\ status \in [Idx -> Status]
    /\ source \in [Idx -> {"none", "signed", "rollup"}]
    /\ pendAtt \in [Idx -> SUBSET Verifiers]
    /\ pendProof \in [Idx -> Proof]
    /\ published \in [Idx -> SUBSET Verifiers]
    /\ inflight \in [Idx -> BOOLEAN]
    /\ violation \in BOOLEAN
    /\ everFinal \subseteq Idx
    /\ rollups \subseteq Idx

Init ==
    /\ cursor = 0
    /\ status = [i \in Idx |-> "none"]
    /\ source = [i \in Idx |-> "none"]
    /\ pendAtt = [i \in Idx |-> {}]
    /\ pendProof = [i \in Idx |-> "none"]
    /\ published = [i \in Idx |-> {}]
    /\ inflight = [i \in Idx |-> FALSE]
    /\ slashes = {}
    /\ violation = FALSE
    /\ everFinal = {}
    /\ rollups = {}

SlashEvt(i, reason) ==
    [slot |-> i, reason |-> reason, src |-> IF i = 0 THEN "none" ELSE source[i],
     blocked |-> violation]

\* SubmitFinality body once the record is provisional, signed, quorum met.
\* verifyTransitionProof: a bad proof -> rejectCheckpointLocked (slash 10%).
\* hashchain-v0 with no proof is accepted optimistically.  The pre-root is
\* taken from whatever record ends at start-1, whatever its status.
\* Fixed: the predecessor must be FINAL (or i is the first slot).
PredFinal(i) == IF i = 1 THEN TRUE ELSE status[i-1] = "final"

\* Fixed: once i is final, a provisional successor that already holds a
\* quorum of pending attestations (and a non-bad pinned proof) is promoted.
Promotable(j) ==
    /\ j \in Idx
    /\ status[j] = "prov" /\ source[j] = "signed" /\ ~violation
    /\ Cardinality(pendAtt[j]) >= Quorum
    /\ pendProof[j] /= "bad"

FinalizeWith(i, proof) ==
    IF proof = "bad"
    THEN IF Fixed
         THEN UNCHANGED <<status, slashes, everFinal>>   \* error returned, nothing recorded
         ELSE /\ status' = [status EXCEPT ![i] = "rej"]
              /\ slashes' = slashes \cup {SlashEvt(i, "proof-fail")}
              /\ UNCHANGED everFinal
    ELSE IF Fixed /\ Promotable(i + 1)
         THEN /\ status' = [status EXCEPT ![i] = "final", ![i + 1] = "final"]
              /\ everFinal' = everFinal \cup {i, i + 1}
              /\ UNCHANGED slashes
         ELSE /\ status' = [status EXCEPT ![i] = "final"]
              /\ everFinal' = everFinal \cup {i}
              /\ UNCHANGED slashes

CanFinalize(i, atts) ==
    /\ status[i] = "prov"
    /\ source[i] = "signed"
    /\ ~violation                     \* open authority violation blocks approval
    /\ Cardinality(atts) >= Quorum
    /\ Fixed => PredFinal(i)

(* SubmitCheckpoint: VerifyCheckpointQuorum enforces start == LastHeight+1,  *)
(* then the record is written at key (chain,start) and the cursor advances. *)
Admit ==
    /\ cursor < N
    /\ LET i == cursor + 1 IN
        /\ Fixed => status[i] \in {"none", "rej"}   \* never overwrite a live record
        /\ cursor' = i
        /\ status' = [status EXCEPT ![i] = "prov"]
        /\ source' = [source EXCEPT ![i] = "signed"]
        /\ pendAtt' = [pendAtt EXCEPT ![i] = {}]
        /\ pendProof' = [pendProof EXCEPT ![i] = "none"]
        /\ published' = [published EXCEPT ![i] = {}]
        /\ inflight' = [inflight EXCEPT ![i] = FALSE]
    /\ UNCHANGED <<slashes, violation, everFinal, rollups>>

(* SubmitRollup -> ProjectRollup: writes records[(chain,start)] with no     *)
(* existence or status check; the projection is provisional forever.        *)
(* Fixed: the projection is stored under its own rollup key, once.        *)
ProjectRollup(i) ==
    /\ RollupsEnabled
    /\ status[i] /= "none"            \* a rollup batch covering an anchored range
    /\ IF Fixed
       THEN /\ i \notin rollups
            /\ rollups' = rollups \cup {i}
            /\ UNCHANGED <<status, source, pendAtt, pendProof, published, inflight>>
       ELSE /\ ~(status[i] = "prov" /\ source[i] = "rollup")
            /\ status' = [status EXCEPT ![i] = "prov"]
            /\ source' = [source EXCEPT ![i] = "rollup"]
            /\ pendAtt' = [pendAtt EXCEPT ![i] = {}]
            /\ pendProof' = [pendProof EXCEPT ![i] = "none"]
            /\ published' = [published EXCEPT ![i] = {}]
            /\ inflight' = [inflight EXCEPT ![i] = FALSE]
            /\ UNCHANGED rollups
    /\ UNCHANGED <<cursor, slashes, violation, everFinal>>

(* SubmitProofAttestation by an honest verifier, with or without a proof.   *)
(* Order in code: verify att -> pin proof (if pending empty) -> dedup ->    *)
(* append -> re-verify all -> quorum? -> SubmitFinality(pending proof).     *)
HonestAttest(v, i, p) ==
    /\ status[i] = "prov"
    /\ source[i] = "signed"
    /\ v \notin pendAtt[i]
    /\ ~(p /= "none" /\ pendProof[i] \notin {"none", p})   \* else "different transition proof" error
    /\ LET pp   == IF p /= "none" /\ pendProof[i] = "none" THEN p ELSE pendProof[i]
           atts == pendAtt[i] \cup {v}
       IN /\ pendProof' = [pendProof EXCEPT ![i] = pp]
          /\ pendAtt' = [pendAtt EXCEPT ![i] = atts]
          /\ published' = [published EXCEPT ![i] = atts]  \* GET checkpoints exposes pending_attestations
          /\ IF CanFinalize(i, atts)
             THEN FinalizeWith(i, pp)
             ELSE UNCHANGED <<status, slashes, everFinal>>
    /\ UNCHANGED <<cursor, source, inflight, violation, rollups>>

(* The chain's poster sends a one-shot FinalityRecord (all attestations) as *)
(* a consensus "finality" tx / HTTP body: visible before it is applied.     *)
HonestOneShotBroadcast(i) ==
    /\ OneShotEnabled
    /\ status[i] = "prov" /\ source[i] = "signed" /\ ~inflight[i]
    /\ inflight' = [inflight EXCEPT ![i] = TRUE]
    /\ published' = [published EXCEPT ![i] = Verifiers]
    /\ UNCHANGED <<cursor, status, source, pendAtt, pendProof, slashes, violation, everFinal, rollups>>

HonestOneShotDeliver(i) ==
    /\ inflight[i]
    /\ inflight' = [inflight EXCEPT ![i] = FALSE]
    /\ IF CanFinalize(i, Verifiers)
       THEN FinalizeWith(i, "good")
       ELSE UNCHANGED <<status, slashes, everFinal>>
    /\ UNCHANGED <<cursor, source, pendAtt, pendProof, published, violation, rollups>>

(* Third party replays an already-public attestation with a junk proof.     *)
(* Audited code: the pin happens before the dedup early return, so it       *)
(* sticks.  Fixed: dedup first, and a proof is pinned only after it passes  *)
(* the Oracle-side verifier, so a junk proof is refused and nothing changes.*)
AttackerPinProof(v, i) ==
    /\ AttackerEnabled /\ ~Fixed
    /\ status[i] = "prov" /\ source[i] = "signed"
    /\ v \in published[i]
    /\ pendProof[i] = "none"
    /\ pendProof' = [pendProof EXCEPT ![i] = "bad"]
    /\ UNCHANGED <<cursor, status, source, pendAtt, published, inflight, slashes, violation, everFinal, rollups>>

(* Third party replays a published, not-yet-recorded attestation with no   *)
(* proof.  It is a genuine approval by v, so it counts.                    *)
AttackerReplayAttest(v, i) ==
    /\ AttackerEnabled
    /\ status[i] = "prov" /\ source[i] = "signed"
    /\ v \in published[i] /\ v \notin pendAtt[i]
    /\ LET atts == pendAtt[i] \cup {v} IN
       /\ pendAtt' = [pendAtt EXCEPT ![i] = atts]
       /\ IF CanFinalize(i, atts)
          THEN FinalizeWith(i, pendProof[i])
          ELSE UNCHANGED <<status, slashes, everFinal>>
    /\ UNCHANGED <<cursor, source, pendProof, published, inflight, violation, rollups>>

(* Third party calls POST /oracle/v3/finality with replayed attestations    *)
(* (AttestationMessage does not bind the proof) and a junk proof.           *)
AttackerFinality(i) ==
    /\ AttackerEnabled
    /\ CanFinalize(i, published[i])
    /\ FinalizeWith(i, "bad")
    /\ UNCHANGED <<cursor, source, pendAtt, pendProof, published, inflight, violation, rollups>>

(* sweepExpired: audited code rejects any provisional record past FinalBy, *)
(* rollup or not, even while finality is refused.  Fixed: skipped while the *)
(* chain has an open violation; provisional descendants are cascade-        *)
(* rejected without a slash and the admission cursor rewinds to i-1.        *)
Expire(i) ==
    /\ status[i] = "prov"
    /\ Fixed => ~violation
    /\ IF Fixed
       THEN /\ status' = [j \in Idx |->
                  IF j = i \/ (j > i /\ status[j] = "prov" /\ source[j] = "signed")
                  THEN "rej" ELSE status[j]]
            /\ inflight' = [j \in Idx |-> IF j >= i THEN FALSE ELSE inflight[j]]
            /\ cursor' = IF cursor >= i THEN i - 1 ELSE cursor
       ELSE /\ status' = [status EXCEPT ![i] = "rej"]
            /\ inflight' = [inflight EXCEPT ![i] = FALSE]
            /\ UNCHANGED cursor
    /\ slashes' = slashes \cup {SlashEvt(i, "window-miss")}
    /\ UNCHANGED <<source, pendAtt, pendProof, published, violation, everFinal, rollups>>

(* recordAuthorityViolationLocked: slashes once per (kind, record).         *)
RecordViolation ==
    /\ ViolationsEnabled /\ ~violation
    /\ violation' = TRUE
    /\ slashes' = slashes \cup {SlashEvt(0, "violation")}
    /\ UNCHANGED <<cursor, status, source, pendAtt, pendProof, published, inflight, everFinal, rollups>>

(* Fixed: ResolveAuthorityViolation (internal, operator-token route).       *)
ResolveViolation ==
    /\ Fixed /\ violation
    /\ violation' = FALSE
    /\ UNCHANGED <<cursor, status, source, pendAtt, pendProof, published, inflight, slashes, everFinal, rollups>>

Next ==
    \/ Admit
    \/ RecordViolation
    \/ ResolveViolation
    \/ \E i \in Idx :
          \/ ProjectRollup(i)
          \/ HonestOneShotBroadcast(i)
          \/ HonestOneShotDeliver(i)
          \/ AttackerFinality(i)
          \/ Expire(i)
          \/ \E v \in Verifiers :
                \/ AttackerPinProof(v, i)
                \/ AttackerReplayAttest(v, i)
                \/ \E p \in {"none", "good"} : HonestAttest(v, i, p)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Safety properties the protocol is supposed to provide.                   *)

\* An honest chain whose checkpoint is valid and quorum-approved is never
\* slashed for a failed proof.
NoGriefSlash == \A s \in slashes : s.reason /= "proof-fail"

\* A legacy rollup projection never costs the chain bond.
NoRollupSlash == \A s \in slashes : s.src /= "rollup"

\* The Oracle never slashes a window-miss it made impossible to meet
\* (SubmitFinality refuses every checkpoint while a violation is open).
NoSlashWhileBlocked == \A s \in slashes : ~(s.reason = "window-miss" /\ s.blocked)

\* Finality is irreversible in the queryable index.
FinalStable == \A i \in everFinal : status[i] = "final"

\* A finalized checkpoint never builds on a rejected predecessor.
FinalPredecessorNotRejected ==
    \A i \in Idx : (i > 1 /\ status[i] = "final") => status[i-1] /= "rej"
=============================================================================
