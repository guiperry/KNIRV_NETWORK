# Lift algebra (KNIRVULORA)

Source: `internal/compiler/engines/connector_core.py`, `internal/compiler/engines/derive_connector.py`, `internal/compiler/engines/path_a_svd.py`.

## Shapes
- P_in shape: K x d_in (`build_connector`: `p_in = embed_rows(v_tgt, canonical_dim)`).
- P_out shape: d_out x K (`p_out = embed_cols(u_tgt @ rotation_out.T, canonical_dim)`).
- A_core = A_native · P_inᵀ (r x K); B_core = P_outᵀ · B_native (K x r). Consumer: A_target = A_core · P_in, B_target = P_out · B_core. Shapes check.

## Orthonormality
- P_in rows and P_out columns come from truncated SVD bases. Rows of P_in are orthonormal in the first k rows and zero elsewhere, so P_in · P_inᵀ = I_k (padded), and P_inᵀ · P_in is the projector onto span(V_tgt,k).
- Consequence: the lift is a projection, not an isomorphism. A_core · P_in equals A_native · (P_inᵀ P_in) only; any component of A_native outside span(V_tgt,k) is dropped. The docstring in path_a_svd.py ("reproduces A_tgt exactly") holds only because A_tgt is defined as that projected expression, not as an independent adapter.

## Alignment (the actual well-definedness question)
- `align_bases` (connector_core.py:104-123): when source and target bases differ in ambient width, it returns **identity** and residual `None`.
- `path_a_svd.py:255-256` calls `align_bases(v_src, v_tgt)` and `align_bases(u_src.T, u_tgt.T)` directly, so the same fallback applies to the lift.
- Procrustes (connector_core.py:77-101) runs only for equal widths. For unequal widths, the code maps source coordinate i onto target coordinate i. Nothing in the model justifies that correspondence, so the transfer is a linear re-expression with no defined meaning across frames.
- `derive_connector.py` (standalone, no source) also uses identity (`build_connector`, rotation_out = I).

## Sign ambiguity (not canonicalised)
- `truncated_basis` (connector_core.py:63-74) calls `np.linalg.svd` and does not fix singular-vector signs. Unequal-width identity alignment is sign-dependent: a sign flip of a source or target singular pair changes A_tgt. The code does not test or prevent this. [Not reproduced in this pass; read from code.] The companion claim that Procrustes absorbs sign flips for equal widths is reasoning only and is also [not reproduced in this pass].

## Verdict for the lift
- **Not well-defined in general.** Defined only for equal-width source and target (Procrustes-aligned), and then only as a rank-k projection.
- For unequal widths (the usual case across different base models), the code substitutes identity for a correspondence that does not exist.
- **Disagreement with the code's design claim:** the `align_bases` docstring (connector_core.py:104-123) says identity "is the correct and only meaningful alignment" because the canonical k-space is a shared frame. This note does not accept that. A shared k-space frame exists only if the source and target axes correspond, and across different widths nothing in the model establishes that. The disagreement is deliberate and is the reason for the verdict. Per §5.1 this is the "not well-defined" branch: ship **native adapters for the training model (D3)**. The derive-only connector path stays as a cache artifact, not as a transfer guarantee.
- Refusals that do hold: `require_weight_matrix` refuses missing weights (no RNG fallback); `align_bases` records residual None so callers can see identity alignment was used.

## Follow-ups (not done here)
- Record `alignment` in the bundle metadata as a refusal condition (identity alignment must not bind across widths).
- Canonicalise SVD signs or assert it is unnecessary for equal-width callers.
