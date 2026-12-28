# Canonical vs derived fields

Status: DRAFT for owner sign-off (T-1007, OQ-1335). Items marked **[Proposed]** or **[Open]** are not decided in the sources.

Source: USD_View_Implementation.md §5 item 9 ("Canonical vs derived table for every field"); the individual fields are sourced in the docs linked below.

Related: [scene_manifest_v1.md](scene_manifest_v1.md), [scene_json_v1.md](scene_json_v1.md), [spatial_projection_v1.md](spatial_projection_v1.md), [orb_style_v1.md](orb_style_v1.md), [redaction.md](redaction.md).

## 1. Definitions

- **Canonical**: part of an identity or a signature. Hashed, signed, or both. Two builds that disagree on a canonical field are two different scenes.
- **Derived**: recomputed from canonical inputs. Never hashed or signed on its own. Can be regenerated, so the server may drop and rebuild it.

Source for the split: §4.5 (signed payload) and §4.3 ("the scene's identity doesn't depend on the C++ tool's byte output").

## 2. Table

| Field | Class | Why | Source |
| --- | --- | --- | --- |
| Graph snapshot hash | canonical | Pins the scene to the data | §5 items 1, 2; §10 |
| Layout seed, algorithm, version | canonical | Positions are reproducible only with these | §5 items 1, 2 |
| `positions` (node ID → `[x,y,z]`) | canonical | Part of the projection hashed into the build | §5 item 1 |
| `s_max` per kind | canonical | Radii are reproducible only with it | §4.1 "Size mapping" (recorded in the projection) |
| `generated_at` | derived | Changes on rebuild; not part of identity **[Proposed]** | §5 item 1 |
| `scene.json` hash | canonical | Identity of the scene description | §4.3, §4.5 |
| `scene.glb` hash | canonical | Blob verified against the manifest | §4.3, §4.5 |
| `scene.usdc` hash | canonical | Blob verified against the manifest | §4.5 |
| `eventlog_root`, `artifact_merkle_root` | canonical | Evidence binding | §4.5 |
| Serializer binary hash, OpenUSD version, builder version | canonical | Changes the output bytes; recorded so a verifier knows which tool built it | §4.5; §10 ("each upgrade changes the serializer hash and the golden outputs") |
| `signer_address`, `operator_address` | canonical | Who attested | §4.5 |
| `network_id`, `network_fingerprint` | canonical | Distinct identities per network | §4.5 |
| `tenant` | canonical | Must equal the manifest's tenant in every URI | §4.3 "Rules carried over"; §10 |
| `knirv:uri` attribute | canonical | Entity identity | §5 item 5; §4.3 |
| `knirv:graphId` | canonical | Must match the URI | §5 item 5 |
| `knirv:kind`, `knirv:severity`, `knirv:status`, `knirv:acquisition` | canonical | Shown in external viewers; part of the scene content | §5 item 5; §4.2 |
| `knirv:sizeBucket`, `knirv:sizeDriver`, `knirv:sizeKnown` | canonical | Determine the radius | §4.1 |
| `knirv:sourceSnapshot` | canonical | Pin for the record | §5 item 5; §10 |
| `knirv:evidenceHash` | canonical | Evidence binding | §5 item 5 |
| `knirv:dveUri` | canonical | Opaque DVE reference | §4.3 "DVE reference" |
| Prim names (`Err_<id8>` etc.) | derived | Computed from `knirv:graphId`; the raw ID is in the attribute | §4.1 "USD authoring" |
| Radius (`xformOp:scale`) | derived | From `knirv:sizeBucket` via orb_style_v1 §2.1 | §4.1 |
| Colour (`primvars:displayColor`) | derived | From kind/acquisition via orb_style_v1 §1 | §4.1 |
| Prototype instances | derived | Instancing of the prototypes | §4.1 |
| Expiry (`expires_at`) of the envelope | canonical in the envelope, not in the scene | Set per attestation, independent of scene retention | §10 ("Rotation") |
| Scene retention deadline | derived (server policy) | 90 days, rebuildable | §10 ("Retention") |
| Arena selection, hover, pulse | derived (presentation only) | Never written into the scene | §4.2 |
| "Updated since" badge | derived (viewer-specific) | Depends on the viewer's authorisation | §10 |

## 3. Rules

- A derived field must be recomputable from canonical inputs. If it cannot be, it is canonical by definition, and this table must be updated.
- A canonical field must appear in the signed payload or in a hashed file. Fields that appear in neither are derived.
- The scene's identity is the canonical `scene.json` hash. Changing the C++ tool's byte output does not change identity (§4.3).

## 4. Open points

- **[Open] `tenant`** is the network ID (§10 Decided); if the tenant model changes (user-ID tenants are deferred, §10), this row changes.
- **[Open] `time_samples`** in scene.json (scene_json_v1 §4): classification not stated in the sources. [Proposed] canonical.
- **[Open] Fields not yet in the sources**: any field added to scene.json later needs a row here before it ships.
