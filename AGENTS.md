# AGENTS.md

## Project Overview

KNIRV Network — Decentralized Trusted Execution Network (D-TEN). Turns AI failures into reusable `skill.md` knowledge. Treat "sovereign layers", "IBC" and "D-TEN" as roadmap language unless a specific file or endpoint backs it up. Oracle consolidated into `KNIRV_CORP/packages/server/full_source` (root nodes only, via an encrypted `root.key` in `~/.config/knirv-server/.key/`). KNIRVGATEWAY no longer manages oracle.

## Component Map

| Package | Tech | Module file |
|---------|------|-------------|
| `packages/KNIRVCHAIN` | Go | `packages/KNIRVCHAIN/go.mod` |
| `KNIRV_CORP/packages/server/full_source` | Go 1.25+ | `KNIRV_CORP/packages/server/full_source/go.mod` (backend_server binary is vendored via `//go:embed bin/backend_server`; its source lives in the separate `KNIRV_CORP` repo at `KNIRV_CORP/packages/server/full_source/backend_server`, not under `KNIRV_CORP/packages/server/full_source/backend`) |
| `packages/KNIRVGATEWAY` | Go | `packages/KNIRVGATEWAY/go.mod` |
| `packages/KNIRVBASE/ts` | Node 18+ | `packages/KNIRVBASE/ts/package-lock.json` |
| `packages/KNIRVARENA` | TS/React/Three.js | `packages/KNIRVARENA/src/` |
| `integration-tests` | Go | `integration-tests/go.mod` |
| `modp` | P language | `modp/KnirvNetwork.pproj` |
| Merkle checkpoint protocol | Go + P | `packages/KNIRVCHAIN/internal/checkpoint/`, `packages/KNIRVORACLE/internal/oracle/{mmr,registry}`, `modp/components/oracle/checkpoint_machine.p` |

## Memory System

UnifiedMemorySystem — All knowledge representation in one module.

| Package | Tech | Module file |
|---------|------|-------------|
| `pkg/knirvgraph/` | External graph binary | `pkg/knirvgraph/manager.go` |

## Architecture

**Entry points:**
- KNIRVSERVER: `KNIRV_CORP/packages/server/full_source/main.go` (launcher — spawns the embedded `backend_server` binary as a subprocess) → real backend source is in the **separate `KNIRV_CORP` repo**: `KNIRV_CORP/packages/server/full_source/backend_server/cmd/backend_server/main.go`
- KNIRVGATEWAY: `packages/KNIRVGATEWAY/cmd/gateway/main.go` → `packages/KNIRVGATEWAY/internal/server/`
- KNIRVCHAIN: `packages/KNIRVCHAIN/cmd/knirvchain/` → `packages/KNIRVCHAIN/internal/`

**KNIRVSERVER internals (in `KNIRV_CORP/packages/server/full_source/backend_server`, NOT in this repo):** `internal/services/cognitiveengine/cognitive_engine.go` · `internal/services/onboarding/` · `internal/services/pluginserver/` · `internal/web/guardrail_handlers.go` · `internal/oracle/` (root-node only) · `keyfile/` (root.key / boot.key decryption — auth, login, Cloudflare-creds-from-root.key logic live here)

**KNIRVCHAIN internals:** `internal/mining/` · `internal/validation/` · `internal/auth/` · `internal/cache/` · `internal/database/` · `internal/agent/` · `internal/pricing/` · `internal/classifier/` · `internal/resilience/` · `internal/security/` · `internal/tracing/`

**Node Transformation Flows:**
- `ErrorNode → SkillNode` mining → `skill.md`; the separate mining path still has a live `LoRAAdapterPointer` type, so do not treat it as globally deprecated.
- `ContextNode → CapabilityNode` minting → MCP Server Pointer
- `IdeaNode → PropertyNode` making → Inference NFT Pointer

**Oracle:** Loads the encrypted `root.key` from `~/.config/knirv-server/.key/`. Password via `ORACLE_KEY_PASSWORD` env. Routes at `/oracle/` only when key present.

## Commands

```bash
make tests
make testnet-tests
make testnet-start
make testnet-stop
make testnet-status
```

## Go Tests (Per Package)

```bash
cd KNIRV_CORP/packages/server/full_source && go test -v ./integration-tests/...
cd packages/KNIRVCHAIN && go test -v ./tests/unit/...
cd packages/KNIRVGATEWAY && go test -v ./...
cd integration-tests && go test -v -run "TestKNIRVNEXUS.*"
```

**Ports:** see CLAUDE.md "Confirmed service ports" (most services use Unix sockets).

## Formal Verification (ModP / P Language)

```bash
make test-modp
bash modp/scripts/run-tests.sh
```

**P models:** `modp/events/network_events.p` · `modp/components/base/base_layer.p` · `modp/components/nexus/` · `modp/components/chain/skill_registry.p` · `modp/components/oracle/governance_machine.p` · `modp/components/oracle/checkpoint_machine.p` · `modp/monitors/network_invariants.p` · `modp/tests/network_composition_tests.p`

ModP integration: `integration-tests/modp_formal_verification_test.go`

## Integration Tests

Entry: `integration-tests/cmd/validate_network/main.go` · `integration-tests/validate_network_startup.go`

Config: `integration-tests/config/service-discovery.yaml`

Scripts: `scripts/run-full-demo.sh` · `scripts/validate-testnet-complete.sh` · `integration-tests/run-modp-tests.sh`

## KNIRVARENA (3D RTS)

Source is flat: `packages/KNIRVARENA/src/`

Key: `src/components/KNIRVANAGameVisualization.tsx` · `src/components/game/GameScene.tsx` · `src/engine/TrainingManager.ts` · `src/networking/ArenaClient.ts`

## Supervision Model

KNIRVMODELS includes a local, evidence-aware advisory model for the KNIRV CLI supervisor (see `supervisor_model.md`). The model never executes actions; deterministic reducer/policy/evidence code makes final decisions.

### Source Layout

| Component | Module | Key files |
|-----------|--------|-----------|
| Shared episode schema | `knirvmodels` | `pkg/hashing/schema/supervision.go` |
| Episode collection (Bronze) | `knirvcli` (KNIRV_CORP) | `internal/supervisor/collector/collector.go` |
| Silver/Gold pipeline | `knirvmodels` | `pkg/hashing/supervision/pipeline/` |
| Contrast-set curation | `knirvmodels` | `pkg/hashing/supervision/pipeline/contrast.go` |
| Semantic retrieval | `knirvmodels` | `pkg/hashing/supervision/retriever.go` |
| CLI advisory adapter | `knirvcli` (KNIRV_CORP) | `internal/supervisor/advisor/advisor.go` |
| Attestation/ledger | `knirvmodels` | `pkg/hashing/supervision/attestation.go` |

### Testing

```bash
# Supervision components in knirvmodels
cd packages/KNIRVMODELS && go test ./pkg/hashing/schema/... ./pkg/hashing/supervision/...
# CLI integration in knirvcli
cd packages/cli && go test ./internal/supervisor/...
```

## Conventions

- Each `packages/KNIRV*` is independent — run `go mod tidy` inside the package
- No cross-package Go imports — HTTP/gRPC only for inter-service communication
- TypeScript: `unknown` over `any`; import from `packages/KNIRVBASE/ts/dist/`
- Integration tests hit real services (no mock DB/network)
- New async protocols need corresponding P machine in `modp/components/`
- Oracle routes only when an encrypted `root.key` is present in `~/.config/knirv-server/.key/`
- KNIRVGATEWAY does NOT initialize oracle

<!-- caliber:managed:pre-commit -->
## Before Committing

Before a commit, make sure Caliber has synced the agent configs so they match the code.

First, check if the pre-commit hook is already installed:
```bash
grep -q "caliber" .git/hooks/pre-commit 2>/dev/null && echo "hook-active" || echo "no-hook"
```

- If **hook-active**: the hook handles sync automatically — just commit normally. Tell the user: "Caliber will sync your agent configs automatically via the pre-commit hook."
- If **no-hook**: run Caliber manually before committing:
  1. Tell the user: "Caliber: Syncing agent configs with your latest changes..."
  2. Run: `caliber refresh && git add CLAUDE.md .claude/ .cursor/ .cursorrules .github/copilot-instructions.md .github/instructions/ AGENTS.md CALIBER_LEARNINGS.md .agents/ .opencode/ 2>/dev/null`
  3. After it completes, briefly tell the user what Caliber updated. Then proceed with the commit.

If `caliber` is not found, read `.agents/skills/setup-caliber/SKILL.md` and follow its instructions to install Caliber.
<!-- /caliber:managed:pre-commit -->

<!-- caliber:managed:learnings -->
## Session Learnings

Read `CALIBER_LEARNINGS.md` for patterns and anti-patterns learned from previous sessions.
These are auto-extracted from real tool usage — treat them as project-specific rules.
<!-- /caliber:managed:learnings -->
