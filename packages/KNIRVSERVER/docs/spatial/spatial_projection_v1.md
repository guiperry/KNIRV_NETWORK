# spatial_projection v1

Status: DRAFT for owner sign-off (T-1007, OQ-1335). Items marked **[Proposed]** or **[Open]** are not decided in the sources.

Source: USD_View_Implementation.md §5 item 1; §4 (layout); §4.1 (`s_max` rule); §10 Decided (tenant, snapshot pin, `source_bytes`).

Related: [orb_style_v1.md](orb_style_v1.md), [scene_manifest_v1.md](scene_manifest_v1.md), [scene_json_v1.md](scene_json_v1.md), [canonical_vs_derived.md](canonical_vs_derived.md).

## 1. Purpose

The projection is the deterministic layout output of KNIRVGRAPH's server-side layout (PendingImplementations.md 6.2: "seeded server-side layout producing `projection.json`; same snapshot + seed ⇒ byte-identical output"). It is the input to the scene builder. It holds positions and per-kind scale data; it holds no node metadata (§4.2: "the scene never contains node metadata").

## 2. Fields

Source list: §5 item 1, in order.

| Field | Type | Meaning | Source |
| --- | --- | --- | --- |
| `schema` | string | `"spatial_projection"`, version `1` | §5 item 1 |
| `source_snapshot_hash` | sha256 hex | Hash of the graph snapshot the layout was computed from | §5 item 1; §10 Decided ("Entity URIs are pinned to the graph snapshot hash") |
| `layout.algorithm` | string | Layout algorithm identifier | §5 item 1 |
| `layout.version` | string | Algorithm version | §5 item 1 |
| `layout.seed` | integer | Seed; same snapshot + seed gives identical output | §5 item 1; PI 6.2 |
| `coordinate_system` | object | `{ "units": "metres", "up": "Y" }` | §5 item 1 ("meters, Y-up") |
| `positions` | map node_id → `[x, y, z]` | Node ID to position, metres | §5 item 1 |
| `size_scale` | map kind → `{ "s_max": number, "driver": string }` | Per-kind `s_max` (95th percentile of that kind's driver in the snapshot) and driver name | §4.1 "Size mapping" |
| `filters` | object | Filters applied to the snapshot before layout | §5 item 1 |
| `generated_at` | RFC 3339 UTC string | Time of generation. Not part of the hashed canonical form (see canonical_vs_derived.md) **[Proposed]** | §5 item 1; the byte-identical rule in PI 6.2 requires it to be excluded from the deterministic output **[Proposed]** |

`node_id` is the graph ID. It is not a USD name; USD prim names are derived in scene_json_v1 (§4.1 "USD authoring").

## 3. Coordinate system

Metres, Y-up (§5 item 1). Arena and the USD builder both read the same positions; any change of axis is a builder concern, not a projection concern **[Proposed]**.

## 4. Determinism

- Same snapshot hash + same `layout.version` + same `layout.seed` ⇒ byte-identical `positions` and `size_scale` (PI 6.2; §5 item 1).
- Golden tests: layout goldens are required (PI 6.2 Tests).
- Sizes are not computed here. The projection records `s_max`; the radius is computed from it with [orb_style_v1.md](orb_style_v1.md) §2.1.

## 5. Open points

- **[Open] Layout algorithm name and version.** The sources name no algorithm. The first implementation chooses it; the choice goes into `layout.algorithm` and the golden tests.
- **[Open] Filter schema.** §5 item 1 says "filters" but does not define them. [Proposed] record the exact filter inputs used, so the projection can be reproduced.
- **[Proposed] Hash function for `source_snapshot_hash`.** sha256 is used by the scene manifest and by `knirv://` `sha256` query keys (§4.3), so sha256 is the default here.
