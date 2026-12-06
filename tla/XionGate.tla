------------------------------ MODULE XionGate ------------------------------
(***************************************************************************)
(* KNIRVGATEWAY Xion transaction-send gate (uncommitted xion_routes.go).   *)
(* Code:                                                                    *)
(*   packages/KNIRVGATEWAY/internal/server/xion_routes.go                  *)
(*       xionGate, xionRequestSends, xionRPCBodyIsRead, xionJSONMethod     *)
(*   packages/KNIRVGATEWAY/internal/server/server.go setupRoutes:          *)
(*       /api/xion/{rpc,rest}/ gated; legacy /xion/{rpc,rest}/ still       *)
(*       proxied to the same upstreams with no gate.                       *)
(* Upstream: CometBFT JSON-RPC decodes the request with encoding/json into *)
(* a struct tagged `json:"method"`: key match is case-insensitive and the  *)
(* last matching key wins.                                                  *)
(*                                                                         *)
(* Fixed = FALSE: audited code (finding H4).                               *)
(* Fixed = TRUE: phase-2 fix.  The legacy /xion/rpc/ and /xion/rest/       *)
(* prefixes stay mounted (backward compatible) but go through the same     *)
(* gate, and xionJSONMethod counts every key equal to "method" under       *)
(* Unicode case folding (strings.EqualFold, as encoding/json matches), so  *)
(* "method" + "Method" is ambiguous and treated as a send.                 *)
(***************************************************************************)
EXTENDS Naturals, Sequences

CONSTANTS CaseVariantKeys, LegacyRoutes, Fixed   \* attacker may send "Method"; legacy /xion/rpc mounted

Prefixes == IF LegacyRoutes THEN {"/api/xion/rpc", "/xion/rpc"} ELSE {"/api/xion/rpc"}
Methods  == {"status", "broadcast_tx_sync"}
KeyNames == IF CaseVariantKeys THEN {"method", "Method"} ELSE {"method"}
Pairs    == KeyNames \X Methods
ReadMethods == {"status"}

\* JSON-RPC bodies with one or two top-level method-ish keys, in order.
Bodies == {<<p>> : p \in Pairs} \cup {<<p, q>> : p \in Pairs, q \in Pairs}

VARIABLES req, phase, forwarded, upstreamSend

vars == <<req, phase, forwarded, upstreamSend>>

\* Gate view (xionJSONMethod): exactly one key spelled "method"; else ambiguous -> send.
\* Every key in KeyNames folds to "method"; the audited gate only counts
\* the exact spelling, the fixed gate counts all of them.
ExactIdx(b) == {i \in 1..Len(b) : Fixed \/ b[i][1] = "method"}
GateMethod(b) == LET S == ExactIdx(b) IN
    IF \E i \in S : \A j \in S : i = j THEN b[CHOOSE i \in S : TRUE][2] ELSE "AMBIGUOUS"
GateIsRead(b) == GateMethod(b) \in ReadMethods

\* Upstream view: last key equal to "method" ignoring case.
UpstreamMethod(b) == b[Len(b)][2]      \* every key in KeyNames folds to "method"
UpstreamIsSend(b) == UpstreamMethod(b) \notin ReadMethods

Init ==
    /\ req \in [prefix : Prefixes, body : Bodies, authed : BOOLEAN]
    /\ phase = "gate" /\ forwarded = FALSE /\ upstreamSend = FALSE

Gate ==
    /\ phase = "gate"
    /\ phase' = "done"
    /\ LET gated == req.prefix = "/api/xion/rpc"
           send  == ~GateIsRead(req.body)
           pass  == IF gated THEN (~send \/ req.authed) ELSE TRUE   \* legacy prefix: no gate
           gatedF == IF Fixed THEN TRUE ELSE gated
           passF  == IF gatedF THEN (~send \/ req.authed) ELSE TRUE
       IN /\ forwarded' = passF
          /\ upstreamSend' = (passF /\ UpstreamIsSend(req.body))
    /\ UNCHANGED req

Next == Gate
Spec == Init /\ [][Next]_vars

\* Every transaction broadcast that reaches Xion came from a verified login.
SendsAreAuthenticated == upstreamSend => req.authed

\* Same property restricted to the new /api/xion/rpc route only.
GatedRouteSendsAreAuthenticated == (upstreamSend /\ req.prefix = "/api/xion/rpc") => req.authed
=============================================================================
