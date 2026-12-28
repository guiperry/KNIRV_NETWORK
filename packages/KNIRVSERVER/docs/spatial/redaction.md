# Redaction policy for scenes

Status: DRAFT for owner sign-off (T-1007, OQ-1335). Items marked **[Proposed]** or **[Open]** are not decided in the sources.

Source: USD_View_Implementation.md §5 item 8; §4.2 (what external viewers see); §4.4 (sharing and grants); §4.5 (signer and payload); §10 Decided.

Related: [scene_json_v1.md](scene_json_v1.md) §5 (the attribute allowlist), [canonical_vs_derived.md](canonical_vs_derived.md), [scene_manifest_v1.md](scene_manifest_v1.md).

## 1. Rule

Source: §5 item 8.

- A scene includes only fields on an **allowlist**.
- Never included: **logs, source, credentials, prompts, evidence payloads**.
- Evidence appears as **hash + proxy card** only (`knirv:evidenceHash`; the proxy card is the record shown in the viewer). The payload is never in the scene.

## 2. What external viewers see

Source: §4.2 "External USD viewers".

A click in an external USD viewer shows only the prim's allowlisted attributes: `knirv:uri`, kind, severity, status, size bucket, acquisition. This is deliberately thin. The full metadata stays behind KNIRV authorization.

## 3. Things that are not in a scene at all

Source: §4.2 "Click to metadata"; §4.1 "Size mapping".

- Node metadata. "The scene never contains node metadata" (§4.2).
- Selection, hover and the "being solved" pulse. These are Arena presentation state and are never written into the scene (§4.2).
- The `source_bytes` value is a number only. The builder reads a precomputed value and never opens the source content (§4.1).

## 4. Attributes that name content

- `knirv:dveUri` carries the DVE URI verbatim, as an opaque string (§4.3). Its shape is not parsed. Only the URI is stored; whatever the URI reveals is the URI's own design.
- `knirv:uri` is an identity, not a credential (§4.3 "Rules carried over"). Access still requires the viewer's authorisation at the provider.

## 5. Stale records and grants

Source: §4.2 "Stale records"; §10 Decided ("'Updated since' badge").

- The record shown is the one pinned to the snapshot.
- The "updated since" badge is shown to the owning tenant only, and links to the live record only when the viewer is authorised for it.
- External grant holders see the pinned record and nothing else.

## 6. Sharing

Source: §4.4; §10 Decided ("Sharing").

- Explicit grant plus an expiring NRN token. The NRN token is a zero-value access credential; no pricing.
- A grant does not widen the allowlist. It only decides who may fetch a scene.

## 7. Open points

- **[Open] The allowlist itself.** §5 item 8 defines the allowlist by exclusion. The exact field list for each kind is the `knirv:*` list in scene_json_v1 §5 **[Proposed]**; the owner must sign it off.
- **[Open] Security sign-off.** §5 "Exit criterion": the redaction policy is reviewed by the security owner (T-617 sign-off packet).
- **[Open] `documentsTouched` contents.** §4.1 counts the content of documents named in `documentsTouched` towards `source_bytes`. It is a size value only; the names of those documents are not in the scene. Owner to confirm that document names are not an allowlisted attribute **[Proposed]: not allowlisted**.
