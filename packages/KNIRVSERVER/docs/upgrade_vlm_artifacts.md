# Upgrading: VLM llama-server artifacts must be re-provisioned once

## Summary

After this upgrade, a llama-server artifact built before it is no longer accepted.
KNIRVSERVER does not rebuild it during normal startup. The vision (VLM) server stays
down in a `degraded` state until an operator runs `vlm-provision` once per host.
Nothing else in KNIRVSERVER is affected by this step.

## Which artifacts are rejected

Each built variant lives in `<vlm data dir>/bin/<variant>/` and holds two files:

- `llama-server`: the binary.
- `knirv-build.json`: the build record.

`hasBuild` (`internal/vlmserver/build.go`) accepts an artifact only if all of these hold:

| Check | Field in `knirv-build.json` | Expected value |
|---|---|---|
| llama.cpp source commit | `commit` | `LlamaCppCommit` (`785322d17f2d51e5185cf996a1f4e46d87640841`) |
| Variant | `variant` | the variant being started |
| Build recipe | `recipe` | `buildRecipe` (`v3-no-runtime-ui-or-ccache`) |
| CMake arguments | `cmake_args` | identical to the current spec |
| **Cache key (new)** | `cache_key` | equal to `CacheKey(spec)` |
| **Binary digest (new)** | `artifact_sha256` | SHA-256 of `llama-server` |

The two bold rows are new in this upgrade. Records written before the upgrade contain
only `variant`, `commit`, `cmake_args`, `recipe` and `built_at`. They have no
`cache_key` and no `artifact_sha256`, so **every HEAD-era artifact fails the check**,
whatever its CPU or CUDA variant. The cache key also now includes detected CPU flags
when there are any, so a CPU artifact built on a host with detected flags cannot match
an old record either.

Artifacts built by `vlm-provision` after the upgrade write both new fields and are accepted.

## What the host shows until you re-provision

1. KNIRVSERVER logs that the VLM is degraded and will not restart until an explicit
   reprovision (`internal/vlmserver/supervisor.go:232-234`).
2. The state is written to `<vlm data dir>/bin/vlm-degraded-state.json`, with
   `"state": "degraded"` and a reason such as:

   `vlm: artifact missing for cpu; run vlm-provision`

   CUDA variants keep their name in the reason (for example `cuda-sm86`). Every
   `cpu-*` variant is reported as `cpu`. The per-variant error is
   `verified llama-server artifact missing for <variant>: provision it with the explicit VLM reprovision command`.
3. The state file survives restarts. Normal boot only reads it, so the degradation does
   not clear by itself.

If a CUDA artifact is missing but a CPU one is present, the supervisor logs
`CUDA artifact unavailable ...; trying CPU artifact; use vlm-provision to retry CUDA`
and starts on CPU (`supervisor.go:571`).

## How to re-provision

`vlm-provision` is the only path that builds llama-server. Run it once per host:

```bash
vlm-provision -data-dir <vlm data dir>
```

- `-data-dir` is required. The launcher uses `filepath.Join(<app data dir>, "vlm")`
  (`internal/launcher/local_inference.go:99-103`). Use the same path.
- The command probes the host, chooses a build variant (CUDA when `nvcc` is found,
  otherwise CPU), clones llama.cpp at the pinned commit, builds it, and writes the new
  record. A CUDA build needs the CUDA toolkit, and a source build needs cmake, git and a
  C++ compiler. This needs network access to fetch the llama.cpp source.
- On success the degraded-state file is cleared (`internal/vlmserver/provisioning_state.go:156`).
  Restart KNIRVSERVER and check the log for the VLM state. I did not verify whether a
  running instance picks up the new artifact without a restart.
- On failure the command exits non-zero and records a provisioning failure in
  `provisioning-state.json`.

This step is required on every host that ran a HEAD-era VLM build. It is not needed
on hosts where local inference was disabled with `-no-llama`.
