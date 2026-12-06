# KNIRV Network P Model (`modp`)

This directory contains a formal model of the KNIRV Network, written in the P language. P is a state machine-based programming language for modeling and testing asynchronous, event-driven systems. This model is used to verify the correctness of the KNIRV Network's design and implementation by checking for deadlocks, race conditions, and other concurrency-related bugs.

## Project Structure

The `modp` directory is structured as a standard P project:

-   `KnirvNetwork.pproj`: The main project file that defines the project's name, input files, and output directory.
-   `types/`: Contains P files defining the data types used throughout the model.
    -   `network_types.p`: Defines common data structures and types for the entire network model.
-   `events/`: Contains P files defining the events (messages) that can be sent between state machines.
    -   `network_events.p`: Defines the set of events that represent interactions between the different network components.
-   `components/`: Contains the P state machine models for the various components of the KNIRV Network.
    -   `oracle/`: Models the KNIRVORACLE component and its internal state machines.
    -   `chain/`: Models the KNIRVCHAIN component.
    -   `graph/`: Models the KNIRVGRAPH component.
    -   `router/`: Models the KNIRVROUTER component.
    -   `nexus/`: Models the KNIRVSERVER component.
    -   `base/`: Models the KNIRVBASE component.
-   `monitors/`: Contains P monitors that specify safety and liveness properties of the system.
    -   `network_invariants.p`: Defines the global invariants that must hold true for the network to be considered correct.
-   `tests/`: Contains the test scenarios for the model.
    -   `network_composition_tests.p`: Defines test cases that compose different components and run them against the monitors.
-   `output/`: The default directory where the output of the P model checker (`PChecker`) is generated.
-   `scripts/`: Contains helper scripts for building, testing, and managing the model.

## Getting Started

To build and test this model, you will need to have the P language toolchain installed.

### Building the Model

The model can be compiled using the `p compile` command. This will generate a C# or C representation of the model.

```bash
# Navigate to the modp directory
cd modp

# Compile the project
p compile
```

This command reads the `KnirvNetwork.pproj` file and compiles all the specified P files into a single executable or library in the `output` directory.

### Running Tests

Once the model is compiled, you can use the `p check` command to run the tests. This command systematically explores the state space of the model to find bugs.

```bash
# Run the test cases
p check -tc <test_case_name> -s <number_of_schedules>
```

-   `<test_case_name>` should be replaced with the name of a test case defined in `tests/network_composition_tests.p`.
-   `<number_of_schedules>` is the number of execution paths the model checker should explore.

## Modeling Approach

The KNIRV Network is modeled as a collection of communicating state machines. Each component of the network (e.g., `KNIRVORACLE`, `KNIRVCHAIN`) is represented by one or more P state machines. These machines communicate with each other by sending and receiving events, which are defined in the `events/` directory.

The `monitors/` directory contains special state machines called monitors, which observe the behavior of the system and check if it conforms to the specified safety and liveness properties. If a monitor detects a violation of an invariant, `PChecker` will report an error.

This approach allows us to formally verify the design of the KNIRV Network and ensure that it is free from a large class of concurrency bugs.

## Audit status (2026-12-03 EST)

This was checked against the working tree, including uncommitted edits. See
`../tla/README.md` for the state-machine inventory and `../tla/FINDINGS.md`
for the findings.

### Changes in this audit

- `components/oracle/checkpoint_machine.p` was rewritten to match the current
  `KNIRVORACLE/internal/oracle/finality.go` and `checkpoint_store.go`. It now
  covers:
  - the continuity cursor
  - proof pinning before dedup
  - quorum ⌈2/3⌉
  - the proof-fail slash
  - the authority-violation gate
  - rollup projection
  - expiry of any provisional record

  The old model's duplicate-ID rejection, oracle-height ticks and single-shot
  finality no longer exist in the code.
- New file `components/graph/error_visibility.p` models KNIRVGRAPH
  error-node visibility and dedup (`internal/network/rpc.go` createErrorCommit).
- New file `components/chain/checkpoint_poster.p` models the KNIRVCHAIN
  checkpoint builder/runtime and the Oracle cursor.
- `components/oracle/replication_machine.p` now models a source data fault
  (a signed head with mismatched unsigned data) and adds the
  `ReplicationSourceFaultMonitor`.
- `scripts/run-tests.sh` has two new positive tests (`ErrorNodeVisibility`,
  `CheckpointPosterDelivery`) and a `findings` command for the
  `OpenFinding*` tests. These model the current, buggy behaviour, so they
  report a bug until the code is fixed. They are not part of `all`.
- `scripts/pcheck_all.sh` runs every test and prints pass, or BUG with the
  failing assertion.
- Phase 2 (fixes, 2026-12-03): the machines take a `fixed` flag. Every former
  `OpenFinding*` test is now a positive test of the fixed behaviour
  (`*Fixed`, `*Recovers`, `*Refused`, `CheckpointOrderedFinality`,
  `ErrorVisibilityNoVerifierHonest`) plus a `Broken*` negative test that runs
  the audited behaviour and must find the bug. `OPEN_FINDING_TESTS` is empty,
  so `findings` runs nothing. Result: 31/31 positives pass, 22/22 negatives
  find their bug (1000 schedules; `tla/results/P_CHECK_RESULTS.txt`).

### Known stale / unverified coverage (not rewritten)

| Area | Status |
|---|---|
| `components/router/*` | Models a KNIRVROUTER package that does not exist in this repo; only `packages/KNIRVGRAPH/docs/KNIRVROUTER_INTEGRATION_SUMMARY.md` mentions it. |
| `components/nexus/*` (validation, sandbox) | The logic lives in KNIRV_CORP, which is not in this repo. KNIRVSERVER only has `internal/dveevidence`. Not verifiable here. |
| IBC in chain/oracle models | Roadmap-level. `KNIRVORACLE/internal/oracle/ibc` has 2 files; not re-audited. |
| Token, governance, economics, consensus, base, graph knowledge, chain registries (July 2026 models) | Not re-audited in detail in this pass. |
| `components/authority/*` | Missing the bond hold and the root exemption added to the code after 2026-11-04. |
| Launcher retry, gateway rate limiter, TURN credentials, Xion gate | No P machines (synchronous handlers); modelled in TLA+ only (`../tla`). |
