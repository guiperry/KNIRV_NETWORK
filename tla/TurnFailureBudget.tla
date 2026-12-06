-------------------------- MODULE TurnFailureBudget --------------------------
(***************************************************************************)
(* KNIRVGATEWAY POST /api/turn/credentials failure budget (uncommitted).   *)
(* Code: packages/KNIRVGATEWAY/internal/server/turn_credentials.go         *)
(*   withTurnCredentials: turnFailureBlocked (read-only check) ...         *)
(*   ... deps.identify / verifyAdminBearer (the credential guess) ...      *)
(*   ... lim.failures.allow (count) only AFTER the guess was evaluated.    *)
(* Concurrent requests from one peer key run this check-then-act sequence *)
(* in parallel.                                                            *)
(*                                                                         *)
(* Fixed = FALSE: audited code (finding L1).                               *)
(* Fixed = TRUE: phase-2 fix.  The failure slot is reserved atomically     *)
(* (allow) BEFORE the credential is evaluated and refunded (release) when *)
(* the credential turns out valid or the identity service is down.        *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS Reqs, Limit, Fixed

VARIABLES pc, failures, guesses

vars == <<pc, failures, guesses>>

Init == pc = [r \in Reqs |-> "start"] /\ failures = 0 /\ guesses = 0

\* turnFailureBlocked: refuse if the budget is already used.
Check(r) ==
    /\ pc[r] = "start"
    /\ pc' = [pc EXCEPT ![r] = IF failures >= Limit THEN "refused" ELSE "checked"]
    /\ failures' = IF Fixed /\ failures < Limit THEN failures + 1 ELSE failures
    /\ UNCHANGED guesses

\* The bearer token is evaluated (a guess), it fails, and only then is the
\* failure counted (allow() saturates at Limit, so the count is capped).
GuessAndCount(r) ==
    /\ pc[r] = "checked"
    /\ guesses' = guesses + 1
    /\ failures' = IF Fixed THEN failures   \* already reserved in Check
                   ELSE IF failures < Limit THEN failures + 1 ELSE failures
    /\ pc' = [pc EXCEPT ![r] = "done"]

\* Fixed: a valid credential refunds the reserved slot (never below 0).
GuessOk(r) ==
    /\ Fixed /\ pc[r] = "checked"
    /\ failures' = IF failures > 0 THEN failures - 1 ELSE 0
    /\ pc' = [pc EXCEPT ![r] = "done"]
    /\ UNCHANGED guesses

Next == \E r \in Reqs : Check(r) \/ GuessAndCount(r) \/ GuessOk(r)
Spec == Init /\ [][Next]_vars

\* A peer never gets more credential guesses per window than its budget.
GuessBudget == guesses <= Limit
=============================================================================
