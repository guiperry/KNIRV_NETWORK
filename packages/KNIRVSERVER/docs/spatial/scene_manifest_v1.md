# scene-manifest v1

Status: DRAFT for owner sign-off (T-1007, OQ-1335). Items marked **[Proposed]** or **[Open]** are not decided in the sources.

Source: USD_View_Implementation.md §5 item 2; §4.5 "Signing convention, checked against KNIRVSDK" (table and "Canonical payload fields"); §10 Decided (signer chain, rotation, expiry, network ID).

Related: [scene_json_v1.md](scene_json_v1.md), [spatial_projection_v1.md](spatial_projection_v1.md), [redaction.md](redaction.md), [canonical_vs_derived.md](canonical_vs_derived.md), [orb_style_v1.md](orb_style_v1.md).

## 1. What it is

The manifest describes one built scene and is what gets signed. The signature is the attestation that the server built this scene from this snapshot with these tools (§5 item 2).

## 2. Fields

Source: §5 item 2 lists the content; §4.5 "Canonical payload fields" lists the exact signed set. The two lists are merged below and the §4.5 names are used.

| Field | Meaning | Source |
| --- | --- | --- |
| `schema_version` | `1` | §4.5 |
| `network_id` | Network the scene belongs to (the verifier's network profile) | §4.5; §10 "Network ID source" (open: confirm which config value the scene service reads) |
| `network_fingerprint` | Network profile fingerprint | §4.5 |
| `tenant` | Single-tenant: the network ID, from node configuration | §10 Decided |
| `dve_id` | DVE / evidence ID | §5 item 2 |
| `graph_snapshot_hash` | Graph snapshot hash | §5 item 2 |
| `scene_json_sha256` | Hash of canonical `scene.json` | §4.5; §4.3 (`sha256` of canonical scene.json) |
| `scene_glb_sha256` | Hash of `scene.glb` | §4.5; §4.3 "blobs are verified against the signed manifest" |
| `scene_usdc_sha256` | Hash of `scene.usdc` | §4.5 |
| `eventlog_root` | Event log root | §4.5 |
| `artifact_merkle_root` | Artifact Merkle root | §4.5 |
| `serializer_binary_hash` | Hash of the C++ serializer binary | §4.5 |
| `openusd_version` | OpenUSD version | §5 item 2; §4.5 |
| `builder_version` | Builder version (Go scene service) | §5 item 2; §4.5 |
| `layout_seed` | Layout seed | §5 item 2 |
| `asset_hashes` | Asset hashes | §5 item 2 |
| `policy_classification` | Policy classification | §5 item 2 |
| `signer_address` | Bech32 `knirv…` address of `scene-signer` (not a key ID) | §4.5 table: "The manifest carries `signer_address`, not a key ID" |
| `operator_address` | Signing node's scope | §4.5 |
| `authority_record_hash` | Optional | §4.5 |

The manifest's **identity** is the `scene_json_sha256`, not the bytes of the C++ tool's output (§4.3, "Built scene").

## 3. Signing

Source: §4.5.

- Signed as the canonical `knirv.scene_manifest.v1` payload inside a `knirv.message.v1` envelope.
- Reserved domain/purpose pair: domain `knirv.scenes`, purpose `scene-manifest`. New constants in Go, Rust and TypeScript, golden vectors, and a row in the controller plan's reserved-pairs table (§4.5 table).
- Scheme: secp256k1 through `signing.SignMessage` / `VerifyMessage`. Cosmos 64-byte `r|s`, over SHA-256 of the canonical bytes (§4.5).
- Signer: `SceneSigner`, a `signing.RemoteSigner` for the dedicated key `scene-signer`, in the Go scene service (§10 Decided).
- Role: `scene-signer` is a new role. A signer registered for another role is rejected even if its signature is valid (§4.5 "Role").
- Validity: `VerifyMessage` rejects an envelope outside `issued_at − 60s .. expires_at`. `expires_at` = scene expiry (proposed 90 days) plus a grace period. A rebuilt scene gets a new envelope over the same description hash; its URI does not change (§4.5 "Validity window").
- Attestation `expires_at` is set years out and is independent of scene retention, so a downloaded `.usdc` stays verifiable after the server deletes the scene (§10 Decided, Rotation).

## 4. Keys and rotation

Source: §10 Decided ("Signer chain", "scene-signer is an independent random key", "Rotation", "Custody").

- `scene-signer` is an independent random key, not derived from the node key.
- Signer chain: `scenes/<operator>` Oracle chain with `scene-signer` as its sole Author. It does not disturb the `authority/<operator>` quorum.
- Custody until OpenBao lands: a mode-0600 key file (`KNIRV_SCENE_SIGNER_KEY_FILE`) behind `SceneSigner`. Land a minimal `RemoteSigner` interface first.
- Rotation: annual, plus on-demand after suspected exposure. Operator-attended, never automated on a boot node. Retired signers stay in the registry as long as any attestation is meant to verify.

## 5. Open points

- **[Open] Bond amount** for the `scenes/<operator>` chain: economics team (§10 "Still open").
- **[Open] Network ID config key** the scene service reads, and that it equals the verifier's value (§10 "Network ID source").
- **[Open] Verifier-set pinning for Phase 6a** (§10 "Still open"): set digest in the `wasm-publisher` publication, or a second independent Oracle.
- **[Open] Verifier size increase** from `k256`, `ripemd`, `bech32` to be measured before merge (§10).
- **[Proposed] Expiry** 90 days (§4.5, §10).
