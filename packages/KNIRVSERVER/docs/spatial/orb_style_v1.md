# orb-style v1

Status: DRAFT for owner sign-off (T-1007, OQ-1335). Values marked **[Proposed]** or **[Open]** are not decided in the sources and must not be treated as settled.

Machine-readable form: `KNIRV_NETWORK/packages/KNIRVSDK/testvectors/orb_style_v1.json`. That file is the one Arena, the GLB writer and the USD builder must read, so the three cannot drift (source: USD_View_Implementation.md §5 item 6). The worked cases in the JSON follow the rules here exactly.

Related: [spatial_projection_v1.md](spatial_projection_v1.md) (records `s_max`), [scene_json_v1.md](scene_json_v1.md) (`knirv:sizeBucket`, `knirv:sizeKnown` attributes), [canonical_vs_derived.md](canonical_vs_derived.md), [redaction.md](redaction.md).

## 1. Colour per kind

Source: USD_View_Implementation.md §4.1 table; PendingImplementations.md 6.2.

| Kind (`knirv:kind`) | Graph source | Colour | Hex | Source |
| --- | --- | --- | --- | --- |
| `errornode` | `ErrorNode` | Red | `#ff0000` | §4.1 (existing Arena value) |
| `skillnode`, acquisition `earned` | `SkillNode` + badge credential = earned | Blue | `#2f6bff` | §4.1; provisional, design review pending (§10 Decided) |
| `skillnode`, acquisition `purchased` | `SkillNode` + badge credential = purchased | Green | `#00c853` | §4.1; provisional, design review pending |
| `skillnode`, acquisition unknown | `SkillNode` with no known flag | Grey | **[Open]** no hex given in the sources. Proposed `#808080` for review | §4.1: "neutral grey"; §10 Decided: grey orb **and a CI failure** |
| `ideanode` | `IdeaNode` | Yellow | `#ffd400` | §4.1 |
| `propertynode` (product) | `PropertyNode` | White | `#ffffff` | §4.1; §10 Decided: product = PropertyNode, every `propertyType` white for now |

Rules:
- One colour per kind. Selection, hover and the "being solved" pulse are presentation state and never change the base colour (§4.1 notes, §4.2).
- A `skillnode` with unknown acquisition renders grey. The CI check must fail in that case, so a missing flag cannot pass as "earned" (§4.1, §10).
- Red and green have different luminance, and the legend and hover label carry the kind. Colour is never the only cue (§4.1 Accessibility).

## 2. Size: the driver per kind

Source: §4.1 "Size mapping"; §10 Decided "Sizes".

| Kind | Driver (`knirv:sizeDriver`) | Source of the driver value |
| --- | --- | --- |
| `errornode` | `source_bytes` | `len(errorDetails) + len(trace)` (+ `documentsTouched` content, per §4.1), computed at creation and stored on the KNIRVGRAPH node; the builder never opens content (§4.1, §10) |
| `skillnode` | `usage_count` | `usageCount` on `SkillNode` |
| `propertynode` | `market_value` | `marketValue` on `PropertyNode` |
| `ideanode` | none | fixed radius 0.8 (§4.1 "Fixed (0.8)") |

### 2.1 Formula

```
t      = clamp(ln(1 + driver) / ln(1 + s_max[kind]), 0, 1)
bucket = round(t * 7)                       # 8 steps, 0..7
radius = 0.4 + (1.6 - 0.4) * bucket / 7     # metres
```

Source: §4.1 "Size mapping" (code block).

- `s_max[kind]` is the 95th percentile of that kind's driver in the snapshot. It is fixed per snapshot and recorded in the projection, so the same snapshot always gives the same radii (see [spatial_projection_v1.md](spatial_projection_v1.md)).
- `bucket` is stored as `knirv:sizeBucket`; the driver name as `knirv:sizeDriver`.
- Size is comparable only within a kind. The legend and hover label state the driver and its value (§4.1).

### 2.2 Unknown driver

If the driver is unknown (for example an ErrorNode created before `source_bytes` existed, §10): radius **0.8** (baseline), `knirv:sizeKnown = false`. Source: §4.1, §10.

### 2.3 Open points

- **[Open] Baseline vs bucket.** §4.1 says "bucket 3 ≈ the 0.8 baseline". The formula gives bucket 3 = 0.4 + 1.2·3/7 ≈ **0.914**, not 0.8. The baseline 0.8 is used only for unknown driver and ideanodes. Owner to confirm which is intended; the vector uses the formula as written.
- **[Open] Rounding of ties.** `round(t*7)` at exact .5 is not specified. [Proposed] round half up. The vector avoids exact ties.
- **[Open] Fixed-size flag for ideanodes.** Sources do not say whether `knirv:sizeKnown` is `true` or `false` for ideanodes (they have no driver). [Proposed] `true`, because the radius is the defined value, not a fallback.

## 3. Shape and scale

- Every node is a sphere (§4.1 intro).
- USD: one unit-sphere prototype per colour, instanced, with `xformOp:scale` = radius; `primvars:displayColor` plus `UsdPreviewSurface` with an emissive term (§4.1 "USD authoring").
- Arena: one `InstancedMesh` per colour with an instance-to-`graphId` lookup (§4.1 "Scale").

## 4. Worked cases

The JSON vector holds these cases with their expected values. Each one can be recomputed from §1 and §2 above. Example: an ErrorNode with `source_bytes = 1000` and `s_max = 10000`:

- t = ln(1001) / ln(10001) ≈ 0.7501
- bucket = round(0.7501 · 7) = round(5.25) = 5
- radius = 0.4 + 1.2 · 5 / 7 ≈ 1.2571

The gate recomputes every case in the JSON with this formula. A case whose expected values do not match fails the gate.

## 5. Cross-references

- Attributes carried into scene.json: [scene_json_v1.md](scene_json_v1.md) §3.
- Which fields are canonical and which are derived: [canonical_vs_derived.md](canonical_vs_derived.md).
- Source sections: USD_View_Implementation.md §4.1, §4.2 (click resolves `knirv:uri`), §5 items 5–6, §10; PendingImplementations.md 6.1, 6.2.
