# KNIRV Network

[![License: GPL-3.0](https://img.shields.io/badge/License-GPL--3.0-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)
[![Go Version](https://img.shields.io/badge/Go-1.25%2B-blue.svg)](https://golang.org/)
[![Node.js Version](https://img.shields.io/badge/Node.js-18%2B-green.svg)](https://nodejs.org/)
[![TypeScript](https://img.shields.io/badge/TypeScript-Strict-blueviolet.svg)](https://www.typescriptlang.org/)

KNIRV Network is a multi-package platform for guarded AI agent execution. Policies and guardrails wrap agent actions before they run, executions get recorded in audit trails, and failures get mined into reusable `skill.md` knowledge instead of disappearing into a log file nobody rereads.

This repo holds the network services (gateway, chain, graph, oracle, models, agent runtime, adapter compiler, arena, inference library, SDKs, and database) and the desktop client, `KNIRVCLIENT`. The services are compiled here and run as child processes of the node launcher in the sibling [`KNIRV_CORP`](../KNIRV_CORP/README.md) repo, which also holds the CLI, the KNIRVCONTROLLER mobile app, Testlab, and `backend_server`. Start with the desktop client below; for running a node, see `KNIRV_CORP`.

## Where to Start: KNIRVCLIENT

`packages/KNIRVCLIENT` is the desktop entry point for KNIRV. It is a Go and Fyne app, and it opens its window before doing any server work.

```bash
cd packages/KNIRVCLIENT
make build          # writes build/knirv-client
./build/knirv-client
make test
```

The window shows your user mode, the CLI state, the Controller pairing action, and the server link. From there you can:

- Install or update the KNIRV CLI with the official `@knirv/cli` npm installer (`npm install -g @knirv/cli`).
- Pair the desktop with the KNIRV Controller mobile app through a short-lived QR code.
- Register this computer as an OS-side DVE, sync its wallet-backed badges, and pair a locally approved host shell with the Controller.
- Start the CLI model bridge (CLIProxyAPI) and open its management panel.

The client's full behavior, pairing flow, and security model are in [`packages/KNIRVCLIENT/README.md`](./packages/KNIRVCLIENT/README.md). Cross-platform release builds use `make cross` and `make release`.

## What Is Implemented

The safest factual description of the current codebase:

- `KNIRVGATEWAY` provides the public portal, DHT/TURN, tunnel registry, auth, payment, operator, URI services, and the omnichannel (Matrix) messaging bridge
- `KNIRVCHAIN` provides chain-side registry, P2P/discovery, mining, validation, wallet, and data-engine logic
- `KNIRVGRAPH` provides the knowledge graph: Network Resolution Vectors, ErrorNodes/SkillNodes, Proof-of-Solution, and NRN economics
- `KNIRVORACLE` provides root-node governance, checkpoints, and payouts; it only serves `/oracle/*` when an encrypted `root.key` is present
- `KNIRVCLIENT` provides the desktop client described above

Anything beyond that should be treated as roadmap unless it is documented in code or an API spec.

## Architecture: One Repo, Twelve Packages

KNIRVCHAIN started as a single Go monolith. In August 2025 the architecture split into independent packages, each with its own `go.mod`, `Cargo.toml`, or `package.json` and no cross-package Go imports between services. Services talk to each other over HTTP, gRPC, or Unix sockets only, never a direct import.

The services here are not deployed on their own. Each one is built as a binary, and the node launcher in `KNIRV_CORP` (`packages/server/full_source`) embeds it, extracts it, and runs it as a supervised child process. Services coordinate over Unix sockets and a handful of TCP ports; nothing shares a database. The node's startup order, ports, and process tree are documented in the `KNIRV_CORP` README.

## Packages

| Package | Stack | Role |
|---|---|---|
| `KNIRVCLIENT` | Go (Fyne) | `knirv-client`, the desktop entry point. Controller QR login, CLI install/update, CLI-to-Controller and host-shell pairing, OS-side DVE badges, embedded CLIProxyAPI model bridge, a supervised CPA Manager Plus panel for that bridge, gateway tunnel bridge, and the entitlement-gated node installer. |
| `KNIRVGATEWAY` | Go | Public portal, DHT/TURN, tunnel registry, auth, payments, operator and URI routing, omnichannel messaging bridge (vendored Tuwunel Matrix homeserver via `make vendor-tuwunel`). |
| `KNIRVCHAIN` | Go | Node and agent registries, P2P discovery, mining, validation, wallet, data engine, NFT/skill economics, `SYNDICATE_*` transaction types. |
| `KNIRVGRAPH` | Go + TS | Knowledge graph: NRV system, ErrorNodes/SkillNodes, Proof-of-Solution, NRN economics, React graph explorer. |
| `KNIRVORACLE` | Go | Root-node governance, checkpoints, failover, and payouts. Routes only mount when an encrypted `root.key` is present. |
| `KNIRVMODELS` | Go | Repurposed ASIC mining hardware (ex-Bitcoin miners) doing neural-network inference instead of hashing, plus its data/training pipeline. |
| `KNIRVAGENT` | Go | Workspace-aware, tool-using agent runtime for CLI sessions, messaging channels, and managed per-DVE processes. Can use the local `knirvllama` provider. |
| `KNIRVULORA` | Go (+ Python engines) | `ulorad` adapter-compiler daemon and `ulora` CLI: safetensors handling, per-model-family connectors, adapter bundling. Exposed to other services over `ulora.sock`. |
| `KNIRVINFERENCER` | Go library | Shared LLM provider layer (Anthropic, Cerebras, DeepSeek, Gemini, llama) with fallback switching, conversation memory, and context strategy. Imported by `backend_server` in `KNIRV_CORP` as `github.com/guiperry/knirv-inference-go`; not a running service. |
| `KNIRVARENA` | TS / React / Three.js | ERGO (Error Resolution Gaming Operation): the 3D client where human architects submit training data against live error nodes. Its backend is embedded through a wrapper module in `KNIRV_CORP`. |
| `KNIRVBASE` | Go / Rust / TS | Local-first database and sync layer: document collections, CRDTs, vector clocks, peer sync, NRV streaming. Go is the reference implementation. |
| `KNIRVSDK` | Rust core + C ABI / Go / Python / npm | Developer SDKs for KNIRV services, canonical signing formats, and verified WASM modules. (The KNIRV CLI is **not** here; it lives in `KNIRV_CORP/packages/cli`.) |

KNIRVLLAMA has no source package of its own here: `KNIRV_CORP/packages/server/full_source/pkg/knirvllama` wraps a llama.cpp server binary built by `make llama-build`.

### Websites

| Path | What it is |
|---|---|
| `websites/KNIRV.NETWORK` | Static marketing, docs, and product pages for knirv.com. |
| `websites/REGISTRY.KNIRV.NETWORK` | Cloudflare Worker: network node registry and failover control plane. Stores node registrations, validator heartbeats, votes, and state transitions in a Durable Object. Consumed by KNIRVGATEWAY (DHT bootstrap) and KNIRVCHAIN (self-registration). |
| `websites/SYNDICATE.KNIRV.NETWORK` | Static front end for the KNIRV Syndicate bounty network (the actuarial syndicate API lives in `backend_server` in `KNIRV_CORP`). |

## Repository Layout

| Path | What's there |
|---|---|
| `packages/` | The 12 packages listed above. |
| `Makefile` | Root targets for the network packages. Run `make help`. |
| `integration-tests/` | Go integration tests that hit real running services. No mocks. |
| `modp/` | Formal verification models written in the P language, checked with PChecker. |
| `docs/` | Whitepapers, architecture notes, and implementation guides. |
| `scripts/` | Sync and local management scripts. |
| `websites/` | KNIRV.NETWORK, REGISTRY.KNIRV.NETWORK, and SYNDICATE.KNIRV.NETWORK (see [Websites](#websites)). |
| `shared-proto/` | Shared Protobuf definitions (agent, chain, graph, models, lora, memory, signing, ...). |
| `test-reports/` | Generated test output. |

Node builds, deployment, and the container and key tooling live in the private `KNIRV_CORP` repo.

## Testing

```bash
# Per package
cd packages/KNIRVCLIENT && make test
cd packages/KNIRVCHAIN && go test -v ./tests/unit/...
cd packages/KNIRVGATEWAY && go test -v ./...
cd packages/KNIRVGRAPH && go test -v ./...
cd packages/KNIRVORACLE && go test -v ./...
cd packages/KNIRVULORA && go test -v ./...
cd packages/KNIRVINFERENCER && go test -v ./...

# Or everything at once from the repo root
make tests

# Cross-service integration tests (real services, no mocks)
cd integration-tests && go test -v ./...
```

Tests for the node launcher and `backend_server` live in `KNIRV_CORP`.

## Formal Verification

Async protocols get a corresponding P-language model, verified with PChecker.

```bash
bash modp/scripts/run-tests.sh
```

Relevant models:

- `modp/events/network_events.p`
- `modp/components/base/base_layer.p`
- `modp/components/chain/skill_registry.p`
- `modp/components/oracle/governance_machine.p`
- `modp/monitors/network_invariants.p`

## Conventions

- Each `packages/KNIRV*` is independent: `go mod tidy` and builds run inside the package, not at the root
- No cross-package Go imports between services; inter-service communication is HTTP, gRPC, or Unix sockets only. The exceptions are the deliberate `replace` directives that let `backend_server` in `KNIRV_CORP` import the wrapper modules and the KNIRVINFERENCER library
- TypeScript: prefer `unknown` over `any`
- Integration tests hit real services; no mock DB or mock network
- Oracle routes only mount when an encrypted `root.key` is present in `~/.config/knirv-server/.key/`
- Keep secrets out of the repo; use `ORACLE_KEY_PASSWORD`, `BOOT_KEY_PASSWORD`, and friends as environment variables

## Documentation Index

- [`../KNIRV_CORP/README.md`](../KNIRV_CORP/README.md) (sibling repo: node launcher, `backend_server`, CLI, Controller, deployment)
- [`packages/KNIRVCLIENT/README.md`](./packages/KNIRVCLIENT/README.md)
- [`../USER_WORKFLOWS_AND_PRODUCTION_PLAN.md`](../USER_WORKFLOWS_AND_PRODUCTION_PLAN.md) (workspace root)
- [`integration-tests/README.md`](./integration-tests/README.md)
- [`packages/KNIRVGATEWAY/README.md`](./packages/KNIRVGATEWAY/README.md)
- [`packages/KNIRVAGENT/README.md`](./packages/KNIRVAGENT/README.md)
- [`packages/KNIRVBASE/README.md`](./packages/KNIRVBASE/README.md)
- [`packages/KNIRVSDK/README.md`](./packages/KNIRVSDK/README.md)
- [`websites/REGISTRY.KNIRV.NETWORK/README.md`](./websites/REGISTRY.KNIRV.NETWORK/README.md)
- [`packages/KNIRVCHAIN/README.md`](./packages/KNIRVCHAIN/README.md)
- [`modp/README.md`](./modp/README.md)
- [`docs/whitepapers/KNIRV-CLI_Whitepaper.md`](./docs/whitepapers/KNIRV-CLI_Whitepaper.md) (the CLI is built in `KNIRV_CORP/packages/cli`)

## Roadmap Boundary

The repo still contains long-range language about sovereign layers and network flywheels in places. Treat that as roadmap language unless a specific file or endpoint backs it up. The current codebase is strong enough to document as a guarded execution and coordination platform; it is not accurate to describe every aspirational layer as complete.

## Contributing

See [Conventions](#conventions) above, and keep this README in sync when packages, ports, or build commands change.

## License

GPL-3.0
