-------------------------- MODULE BackendStartRetry --------------------------
(***************************************************************************)
(* KNIRVSERVER launcher: backend_server start / readiness / retry           *)
(* (uncommitted edits in launcher.go).                                      *)
(* Code: KNIRV_CORP/packages/server/full_source/internal/launcher/launcher.go                *)
(*   startBackend (health loop polls the socket until the deadline; it     *)
(*     never checks whether the child exited), backendHealthTimeoutError,  *)
(*   retryBackendStart / startBackendWithRetries, stopBackend (SIGTERM,    *)
(*     30 s, SIGKILL, waits 2 s then returns even if Wait() did not       *)
(*     complete: "zombie possible").                                       *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets

CONSTANTS MaxAttempts, KillCanFail

Children == 1..MaxAttempts

VARIABLES
    pc,          \* launcher: "spawn" | "wait" | "stop" | "ok" | "fail"
    attempt,     \* current attempt number
    cstate,      \* per child: "none" | "booting" | "ready" | "crashed" | "dead"
    readyFrom,   \* which child answered the successful /health probe (0 = none)
    retriedCrashed \* a retry was taken although the child had already exited

vars == <<pc, attempt, cstate, readyFrom, retriedCrashed>>

Alive(c) == cstate[c] \in {"booting", "ready"}

Init ==
    /\ pc = "spawn" /\ attempt = 1
    /\ cstate = [c \in Children |-> "none"]
    /\ readyFrom = 0 /\ retriedCrashed = FALSE

Spawn ==
    /\ pc = "spawn"
    /\ cstate' = [cstate EXCEPT ![attempt] = "booting"]
    /\ pc' = "wait"
    /\ UNCHANGED <<attempt, readyFrom, retriedCrashed>>

\* Environment: a booting child becomes ready or crashes.
ChildReady(c) == /\ cstate[c] = "booting" /\ cstate' = [cstate EXCEPT ![c] = "ready"]
                 /\ UNCHANGED <<pc, attempt, readyFrom, retriedCrashed>>
ChildCrash(c) == /\ cstate[c] \in {"booting", "ready"} /\ cstate' = [cstate EXCEPT ![c] = "crashed"]
                 /\ UNCHANGED <<pc, attempt, readyFrom, retriedCrashed>>

\* The probe dials the configured socket path: whichever live child is
\* serving it answers.
ProbeOk ==
    /\ pc = "wait"
    /\ \E c \in Children : cstate[c] = "ready" /\ readyFrom' = c
    /\ pc' = "ok"
    /\ UNCHANGED <<attempt, cstate, retriedCrashed>>

\* Deadline passes with no ready answer -> backendHealthTimeoutError,
\* whether the child is still booting or has already exited.
Timeout ==
    /\ pc = "wait"
    /\ ~\E c \in Children : cstate[c] = "ready"
    /\ IF attempt < MaxAttempts
       THEN /\ pc' = "stop"
            /\ retriedCrashed' = (retriedCrashed \/ cstate[attempt] = "crashed")
       ELSE /\ pc' = "fail" /\ UNCHANGED retriedCrashed
    /\ UNCHANGED <<attempt, cstate, readyFrom>>

\* stopBackend then backendCmd = nil, sleep, next attempt.  With KillCanFail
\* the SIGKILLed child may survive (uninterruptible sleep) and later serve.
Stop ==
    /\ pc = "stop"
    /\ \E survives \in (IF KillCanFail THEN BOOLEAN ELSE {FALSE}) :
          cstate' = [cstate EXCEPT ![attempt] =
                        IF survives /\ cstate[attempt] = "booting" THEN "booting" ELSE "dead"]
    /\ attempt' = attempt + 1
    /\ pc' = "spawn"
    /\ UNCHANGED <<readyFrom, retriedCrashed>>

Next == Spawn \/ ProbeOk \/ Timeout \/ Stop
        \/ \E c \in Children : ChildReady(c) \/ ChildCrash(c)

Spec == Init /\ [][Next]_vars

\* Only a running-but-unready backend is restarted automatically
\* (the stated intent of backendHealthTimeoutError).
RetryOnlyIfRunning == ~retriedCrashed

\* Never two backend_server processes at once (same sockets, port 4001).
AtMostOneBackend == Cardinality({c \in Children : Alive(c)}) <= 1

\* "Backend ready" is reported for the backend this launcher is tracking.
ReadyIsCurrent == pc = "ok" => readyFrom = attempt
=============================================================================
