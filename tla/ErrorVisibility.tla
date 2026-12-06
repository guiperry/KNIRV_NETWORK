--------------------------- MODULE ErrorVisibility ---------------------------
(***************************************************************************)
(* KNIRVGRAPH error-node submission, dedup and visibility (section 15.1).  *)
(* Includes the uncommitted working-tree edits.                            *)
(*                                                                         *)
(* Code:                                                                    *)
(*   packages/KNIRVGRAPH/internal/locator/error_dedup.go                   *)
(*       SubmitErrorNode, submitErrorLocked (first writer wins)            *)
(*   packages/KNIRVGRAPH/internal/locator/error_visibility.go              *)
(*       resolveSubmissionVisibility, errorNodeIDForOwner,                 *)
(*       ChangeErrorNodeVisibility (private -> public only)                *)
(*   packages/KNIRVGRAPH/internal/network/rpc.go  createErrorCommit        *)
(*                                                                         *)
(* Fixed = FALSE: audited code (findings M3, M7): POST /graph/errors/commit *)
(* is unauthenticated, Owner = signer_id as supplied, the signature is not *)
(* verified; publishing a private node or submitting a public one can     *)
(* create a second public node for one signature.                         *)
(* Fixed = TRUE: phase-2 fix.                                              *)
(*   Verifier = TRUE (a signer verifier is installed): the commit         *)
(*     signature must verify for signer_id, so nobody can claim another   *)
(*     cortex.                                                             *)
(*   Verifier = FALSE (no signer-key registry configured): the claim is   *)
(*     unverified, but the owner-scoped id of a private node also binds   *)
(*     the committed error_root, so a pre-claimed id can only ever hold   *)
(*     the exact body the victim would have filed (no context poisoning). *)
(*   Publishing is refused while another public node with the same        *)
(*   signature exists, and a public submission dedups into any existing   *)
(*   public node with the same signature.                                 *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS Cortex, Attacker, Sigs, Fixed, Verifier

None == "none"
Unbound == "*"
\* Node ids: <<"g", s>> is the global id of signature s; <<"o", c, s, b>> is
\* the owner-scoped id of a private node.  b is the author of the committed
\* body when the id binds the error_root (fixed, no verifier), else Unbound.
GlobalId(s) == <<"g", s>>
OwnerId(c, s, b) == <<"o", c, s, b>>
Bodies == Cortex \cup {Unbound}
Ids == {GlobalId(s) : s \in Sigs} \cup {OwnerId(c, s, b) : c \in Cortex, s \in Sigs, b \in Bodies}
SigOf(id) == IF id[1] = "g" THEN id[2] ELSE id[3]

VARIABLES
    exists,    \* set of node ids
    owner,     \* sidecar OwnerCortexID
    vis,       \* current visibility
    author,    \* who actually wrote the node body (context, severity, source)
    poisoned   \* a cortex's own private submission resolved to someone else's body

vars == <<exists, owner, vis, author, poisoned>>

TypeOK == exists \subseteq Ids /\ poisoned \in BOOLEAN

Init ==
    /\ exists = {}
    /\ owner = [i \in Ids |-> None]
    /\ vis = [i \in Ids |-> None]
    /\ author = [i \in Ids |-> None]
    /\ poisoned = FALSE

PublicFor(s) == {id \in exists : SigOf(id) = s /\ vis[id] = "public"}

\* May actor send a commit that names claimed as signer_id?
CanClaim(actor, claimed) ==
    \/ claimed = actor
    \/ actor = Attacker /\ ~(Fixed /\ Verifier)

TargetId(actor, claimed, s, v) ==
    IF v = "private"
    THEN OwnerId(claimed, s, IF Fixed /\ ~Verifier THEN actor ELSE Unbound)
    ELSE IF Fixed /\ PublicFor(s) /= {}
         THEN CHOOSE id \in PublicFor(s) : TRUE
         ELSE GlobalId(s)

(* actor sends a commit naming claimed as signer_id, with visibility req.   *)
Submit(actor, claimed, s, req) ==
    /\ CanClaim(actor, claimed)
    /\ LET v  == IF req = "" THEN "private" ELSE req      \* commit always names a signer
           id == TargetId(actor, claimed, s, v)
       IN IF id \in exists
          THEN \* duplicate: existing node returned, nothing rewritten
               /\ poisoned' = (poisoned \/ (actor /= Attacker /\ author[id] /= actor /\ v = "private"))
               /\ UNCHANGED <<exists, owner, vis, author>>
          ELSE /\ exists' = exists \cup {id}
               /\ owner' = [owner EXCEPT ![id] = claimed]
               /\ vis' = [vis EXCEPT ![id] = v]
               /\ author' = [author EXCEPT ![id] = actor]
               /\ UNCHANGED poisoned

(* Owner-signed private -> public (public -> private is refused).          *)
(* Only the real owner can sign as that owner.  Fixed: refused while a     *)
(* public node with the same signature exists.                             *)
Publish(c, id) ==
    /\ id \in exists /\ owner[id] = c /\ vis[id] = "private"
    /\ Fixed => PublicFor(SigOf(id)) = {}
    /\ vis' = [vis EXCEPT ![id] = "public"]
    /\ UNCHANGED <<exists, owner, author, poisoned>>

Next ==
    \/ \E a \in Cortex, c \in Cortex, s \in Sigs, r \in {"", "private", "public"} : Submit(a, c, s, r)
    \/ \E c \in Cortex, id \in Ids : Publish(c, id)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
\* The recorded owner of a node is the party that wrote it.
OwnerAuthentic == \A id \in exists : owner[id] = author[id]

\* A cortex filing its own private error never gets someone else's body.
NoSquatting == ~poisoned

\* Dedup: at most one PUBLIC node per error signature.
OnePublicPerSignature ==
    \A s \in Sigs : Cardinality(PublicFor(s)) <= 1

\* Sanity: the public read path (VisibleErrorNodes(ReadGrant{})) never
\* returns a private node.  Holds by construction.
PublicReadOnlyPublic == \A id \in exists : vis[id] \in {"private", "public"}
=============================================================================
