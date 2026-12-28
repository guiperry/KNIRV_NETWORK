# scene.json v1 (scene description)

Status: DRAFT for owner sign-off (T-1007, OQ-1335). Items marked **[Proposed]** or **[Open]** are not decided in the sources.

Source: USD_View_Implementation.md §5 items 3, 4, 5; §4.1 "USD authoring"; §4.2 (click, attributes); §4.3 (URIs); §4.5 (scene hash).

Related: [scene_manifest_v1.md](scene_manifest_v1.md), [orb_style_v1.md](orb_style_v1.md), [spatial_projection_v1.md](spatial_projection_v1.md), [redaction.md](redaction.md), [canonical_vs_derived.md](canonical_vs_derived.md).

## 1. Role

`scene.json` is the contract between the Go scene service and the C++ serializer (`KNIRVSERVER/internal/knirvusd`), and the unit of identity: the manifest hashes it (§5 item 3). It is versioned and backward-compatible within a major version.

## 2. Canonical JSON

Source: §5 item 3 ("canonical-JSON rules"); §4.3 "Canonical form".

- Sorted object keys, no insignificant whitespace, UTF-8, numbers in one fixed textual form. Sorted keys are required for anything hashed or signed (§4.3).
- The exact numeric canonicalisation is **[Open]**. The sources require canonical JSON but do not name a standard. [Proposed] RFC 8785 (JCS), pinned by golden vectors.
- `scene.json` hash = sha256 of its canonical bytes.

## 3. Top-level structure

Source: §5 item 3 lists the sections; the names below are [Proposed].

```
{
  "schema": "scene.json",
  "schema_version": 1,
  "stage": { ... },          # stage and layer metadata
  "layer": { ... },
  "prototypes": { ... },     # one per colour (orb_style_v1 §1)
  "prims": [ ... ],          # prim records (§4)
  "mapping": [ ... ]         # record -> USD path table (§6)
}
```

## 4. Prim record

Source: §5 item 3 ("the prim record (path, kind, prototype, radius, color, attributes, time samples)").

| Field | Meaning | Source |
| --- | --- | --- |
| `path` | USD prim path from the namespace (§5 item 4) | §5 item 4 |
| `kind` | `errornode`, `skillnode`, `ideanode`, `propertynode`, plus the namespace roots | §4.3; §5 item 5 `knirv:kind` |
| `prototype` | `/KNIRV/Prototypes/{ErrorOrb,SkillEarnedOrb,SkillPurchasedOrb,IdeaOrb,ProductOrb}` | §5 item 4 |
| `radius` | Metres, from [orb_style_v1.md](orb_style_v1.md) §2.1; written as `xformOp:scale` | §4.1 "USD authoring" |
| `color` | Hex from orb_style_v1 §1 | §4.1 |
| `attributes` | Custom attributes (§5 below) | §5 item 5 |
| `time_samples` | Time samples, if any **[Open]** — the sources list them in §5 item 3 but say nothing about what they carry | §5 item 3 |

### 4.1 Prototype note

The prototype names in §5 item 4 include `SkillEarnedOrb` and `SkillPurchasedOrb`, but orb_style_v1 §1 defines blue and green as two colours of one skill kind. The prototype per colour is the rule ("one unit-sphere prototype per colour", §4.1); the names follow §5 item 4 as written. Owner to confirm the blue skill prototype is `SkillEarnedOrb` and green `SkillPurchasedOrb`.

## 5. Custom attributes

Source: §5 item 5 (exact list); §4.2 (external viewers show the allowlisted subset).

| Attribute | Type | Meaning |
| --- | --- | --- |
| `knirv:uri` | string | Entity URI (§4.3 "Entity"); a plain string, never an `asset`-typed attribute |
| `knirv:graphId` | string | Raw graph ID; must match the URI (§5 item 5) |
| `knirv:kind` | string | Kind |
| `knirv:evidenceHash` | sha256 hex | Evidence hash, if the entity has evidence; evidence appears as hash + proxy card only (§5 item 8) |
| `knirv:severity` | string | Severity (errornode) |
| `knirv:status` | string | Status. "Being solved" becomes this value and a pulse in Arena, not a colour change (§4.1 notes) |
| `knirv:sourceSnapshot` | sha256 hex | Snapshot hash the record is pinned to (§10 Decided) |
| `knirv:sizeBucket` | integer 0..7 | Size bucket (orb_style_v1 §2.1) |
| `knirv:sizeKnown` | boolean | False when the driver is unknown (orb_style_v1 §2.2) |
| `knirv:acquisition` | `earned` \| `purchased` | Skill acquisition (§5 item 5). An unknown value is not written: the skill renders grey and CI fails (orb_style_v1 §1) |
| `knirv:sizeDriver` | string | `source_bytes`, `usage_count` or `market_value` (§4.1) |
| `knirv:dveUri` | string | DVE URI stored verbatim as an opaque string (§4.3 "DVE reference") |

Use `UsdGeom` primitives and instancing only; no custom schema (§5 item 5).

## 6. Mapping table

Source: §5 item 3 ("the mapping table from each record to the USD it produces").

Each `mapping` entry records `{ "record": <prim record id>, "usd_path": <path>, "usd_type": "UsdGeomSphere" }` **[Proposed]**. The sources require the table but do not define its fields.

## 7. Prim naming

Source: §4.1 "USD authoring"; §5 item 4.

- Prim names: `Err_<id8>`, `Skl_<id8>`, `Idea_<id8>`, `Prod_<id8>`, because graph IDs are not valid USD identifiers.
- Namespace: `/KNIRV/DVE_<id>/{Topology,Timeline,Errors/Err_<id8>,Skills/Skl_<id8>,Ideas/Idea_<id8>,Products/Prod_<id8>,Evidence/<hash>,Policy}` (§5 item 4).
- `<id8>` is the first 8 characters of the ID. **[Open]** Collision handling is not specified; for ID prefixes that collide the sources give no rule.

## 8. Derived vs canonical

Which fields are canonical (hashed) and which are derived is in [canonical_vs_derived.md](canonical_vs_derived.md).

## 9. Open points

- **[Open] Canonical JSON standard** (§2).
- **[Open] `time_samples` content** (§4).
- **[Open] `<id8>` collision rule** (§7).
- **[Open] Prototype names for skill colours** (§4.1).
