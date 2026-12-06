--------------------------- MODULE DhtRateLimiter ---------------------------
(***************************************************************************)
(* KNIRVGATEWAY fixed-window rate limiter (uncommitted rewrite), one shard. *)
(* Shared by /api/dht/* (reads per client IP, writes per subject), the     *)
(* TURN credential route and the new /api/xion/* gate.                     *)
(*                                                                         *)
(* Code: packages/KNIRVGATEWAY/internal/server/dht_routes.go               *)
(*   dhtRateLimiter.allow, rotateIfDue, dhtRateShard.rotate,               *)
(*   makeRoomLocked, lookupLocked, release; read keys use dhtClientKey    *)
(*   (IPv4 address or IPv6 /64 since phase 2, finding L3; not modelled).   *)
(*                                                                         *)
(* One shard with capacity Cap stands for dhtRateShardCap (625).  Time is  *)
(* in ticks; W ticks = dhtRateWindow.                                      *)
(*                                                                         *)
(* Fixed = FALSE: audited code (finding M5).                               *)
(* Fixed = TRUE: phase-2 fix.  Each shard also keeps an overflow sketch    *)
(* per generation (count-min in the code; modelled here as exact per-key   *)
(* counters, i.e. no hash collisions).  Evicting a live entry spills its   *)
(* count into the current sketch; a key without a table slot is charged    *)
(* the sketch estimate of the current + previous generation; when every    *)
(* slot is saturated a fresh key is counted in the sketch instead of being *)
(* refused.  The estimate never under-counts, so eviction no longer        *)
(* resets a budget.  Residual (not modelled): count-min collisions can     *)
(* over-count, i.e. refuse an innocent key, only while a shard is under    *)
(* pressure.  Code: 3 rows x 16384 uint16 cells per shard per generation,  *)
(* conservative update, allocated lazily.                                  *)
(***************************************************************************)
EXTENDS Integers, Sequences, FiniteSets

CONSTANTS Keys, Cap, L, W, T, R, Fixed

NoE == [s |-> 0, c |-> 0]
Present(e) == e.c > 0

VARIABLES now, genStart, cur, lru, prev, reqs, allowedAt, badRefusal, skCur, skPrev, freshRefused

vars == <<now, genStart, cur, lru, prev, reqs, allowedAt, badRefusal, skCur, skPrev, freshRefused>>

Zero == [k \in Keys |-> 0]

Empty == [k \in Keys |-> NoE]

TypeOK ==
    /\ now \in 0..T /\ genStart \in -1..T /\ reqs \in 0..R
    /\ Len(lru) <= Cap /\ badRefusal \in BOOLEAN

Init ==
    /\ now = 0 /\ genStart = -1 /\ cur = Empty /\ lru = <<>> /\ prev = Empty
    /\ reqs = 0 /\ allowedAt = [k \in Keys |-> [t \in 0..T |-> 0]]
    /\ badRefusal = FALSE
    /\ skCur = Zero /\ skPrev = Zero
    /\ freshRefused = FALSE

Remove(s, k) == SelectSeq(s, LAMBDA x : x /= k)
Live(e) == Present(e) /\ now - e.s < W
Saturated(e) == Live(e) /\ e.c >= L
MaxOf(S) == CHOOSE m \in S : \A n \in S : n <= m

RECURSIVE SumTo(_, _, _)
\* grants to k at ticks lo..hi
SumTo(k, lo, hi) == IF lo > hi THEN 0 ELSE allowedAt[k][lo] + SumTo(k, lo + 1, hi)

Tick ==
    /\ now < T
    /\ now' = now + 1 /\ reqs' = 0
    /\ UNCHANGED <<genStart, cur, lru, prev, allowedAt, badRefusal, skCur, skPrev, freshRefused>>

Allow(k) ==
    /\ reqs < R
    /\ reqs' = reqs + 1
    /\ LET rot  == genStart /= -1 /\ now - genStart >= W
           drop == genStart /= -1 /\ now - genStart >= 2 * W
           c1 == IF rot THEN Empty ELSE cur
           l1 == IF rot THEN << >> ELSE lru
           p1 == IF rot THEN (IF drop THEN Empty ELSE cur) ELSE prev
           gs == IF genStart = -1 \/ rot THEN now ELSE genStart
           sc1 == IF rot THEN Zero ELSE skCur
           sp1 == IF rot THEN (IF drop THEN Zero ELSE skCur) ELSE skPrev
           est == IF Fixed THEN sc1[k] + sp1[k] ELSE 0
           \* grants to k in the last two windows (ticks now-2W+1 .. now)
           recent == \E t \in 0..T : t <= now /\ now - t < 2 * W /\ allowedAt[k][t] > 0
           \* refusal is legitimate only for a key that is itself saturated
           \* Fixed: a key tracked in the overflow sketch is charged per
           \* generation (current + previous), so a refusal is also earned when
           \* the key itself used L grants within the last two windows.
           recentCount == SumTo(k, IF now >= 2 * W - 1 THEN now - (2 * W - 1) ELSE 0, now)
           earned == \/ Saturated(c1[k]) \/ (~Present(c1[k]) /\ Saturated(p1[k]))
                     \/ (Fixed /\ recentCount >= L)
           Grant == allowedAt' = [allowedAt EXCEPT ![k][now] = @ + 1] /\ UNCHANGED <<badRefusal, freshRefused>>
           Refuse == /\ UNCHANGED allowedAt
                     /\ badRefusal' = (badRefusal \/ ~earned)
                     /\ freshRefused' = (freshRefused \/ ~recent)
       IN /\ genStart' = gs
          /\ IF Present(c1[k])
             THEN LET e == c1[k]
                      l2 == <<k>> \o Remove(l1, k)    \* MoveToFront before the check
                  IN IF ~Live(e)
                     THEN cur' = [c1 EXCEPT ![k] = [s |-> now, c |-> 1]] /\ lru' = l2 /\ prev' = p1 /\ Grant /\ skCur' = sc1 /\ skPrev' = sp1
                     ELSE IF e.c >= L
                          THEN cur' = c1 /\ lru' = l2 /\ prev' = p1 /\ Refuse /\ skCur' = sc1 /\ skPrev' = sp1
                          ELSE cur' = [c1 EXCEPT ![k] = [s |-> e.s, c |-> e.c + 1]] /\ lru' = l2 /\ prev' = p1 /\ Grant /\ skCur' = sc1 /\ skPrev' = sp1
             ELSE LET w == p1[k]
                      expired == ~Present(w) \/ ~Live(w)
                  IN IF Present(w) /\ ~expired /\ w.c >= L
                     THEN cur' = c1 /\ lru' = l1 /\ prev' = p1 /\ Refuse /\ skCur' = sc1 /\ skPrev' = sp1  \* saturated in prev: leave it
                     ELSE LET full  == Len(l1) >= Cap
                              cands == {i \in 1..Len(l1) : ~Saturated(c1[l1[i]])}
                              base  == IF Present(w) /\ ~expired THEN w.c ELSE 0
                          IN IF Fixed /\ base + est >= L
                             THEN \* the sketch says k already used its budget
                                  cur' = c1 /\ lru' = l1 /\ prev' = p1 /\ Refuse /\ skCur' = sc1 /\ skPrev' = sp1
                             ELSE IF full /\ cands = {}
                             THEN IF Fixed
                                  THEN \* every slot saturated: count k in the sketch, serve it
                                       /\ cur' = c1 /\ lru' = l1 /\ prev' = p1
                                       /\ skCur' = [sc1 EXCEPT ![k] = @ + 1] /\ skPrev' = sp1
                                       /\ Grant
                                  ELSE cur' = c1 /\ lru' = l1 /\ prev' = p1 /\ Refuse /\ skCur' = sc1 /\ skPrev' = sp1     \* every entry saturated
                             ELSE LET victim == IF full THEN l1[MaxOf(cands)] ELSE k
                                      ve == c1[victim]
                                      c2 == IF full THEN [c1 EXCEPT ![victim] = NoE] ELSE c1
                                      l2 == IF full THEN Remove(l1, victim) ELSE l1
                                      ne == IF Present(w) /\ ~expired
                                            THEN [s |-> w.s, c |-> w.c + est + 1]
                                            ELSE [s |-> now, c |-> est + 1]
                                  IN /\ cur' = [c2 EXCEPT ![k] = ne]
                                     /\ lru' = <<k>> \o l2
                                     /\ prev' = IF Present(w) THEN [p1 EXCEPT ![k] = NoE] ELSE p1
                                     /\ skCur' = IF Fixed /\ full /\ Live(ve)
                                                  THEN [sc1 EXCEPT ![victim] = @ + ve.c] ELSE sc1
                                     /\ skPrev' = sp1
                                     /\ Grant
    /\ UNCHANGED now

Next == Tick \/ \E k \in Keys : Allow(k)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
\* A key is never granted more than L requests in one tick (its fixed window
\* is W >= 1 ticks long, so L per tick is the most the design allows).
PerKeyBudget == \A k \in Keys, t \in 0..T : allowedAt[k][t] <= L

\* A key that has not used its own budget (in its own current window) is
\* never refused.
NoInnocentRefusal == ~badRefusal

\* A key with no grant at all in the last two windows is never refused
\* (the DoS half of M5: a shard full of saturated keys must not lock out
\* fresh keys).
NoFreshRefusal == ~freshRefused
=============================================================================
