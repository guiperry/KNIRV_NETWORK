# KNIRVORACLE network mode and heartbeat

This note documents the operator-facing defaults resolved by
`LoadConfigFromEnv` in `internal/oracle/config.go`.

## Production host with no mode variable

Owner decision 2026-11-28 00:11 ET (Q332): heartbeat OFF (`BlockTime=0`) IS the
intended production behaviour for a production node with no mode variable set.
This is held on purpose pending liveness verification at zero heartbeat.

When `KNIRV_NETWORK_MODE` is unset/empty and `KNIRV_TESTNET` is not an exact
`true|1|yes` value, Oracle resolves to:

- `NetworkID`: `knirv-mainnet`
- `BlockTime`: `0` (periodic heartbeat disabled)

`ChainID` remains `knirvoracle-1`; it is distinct from mode-specific
`NetworkID`.

## Setting mode explicitly

`KNIRV_NETWORK_MODE` wins over `KNIRV_TESTNET`. Recognized production values are
`production`, `prod`, `mainnet` (case-insensitive, trimmed). Any other non-empty
explicit mode resolves as testnet in the current config path. Explicit testnet
resolves to `NetworkID=knirv-testnet`, `BlockTime=30m` unless overridden.

Legacy `KNIRV_TESTNET` is parsed with Gateway-equivalent exact matching:
`true|1|yes` select testnet; values like `TRUE`, `Yes`, ` true`, `true ` do not.

## Enabling or tuning heartbeat

Set `ORACLE_BLOCK_TIME` to an integer number of seconds. An explicit
`ORACLE_BLOCK_TIME` always wins over the network-mode default, in either
direction:

- Production with periodic heartbeat: `ORACLE_BLOCK_TIME=120`
- Explicitly keep heartbeat off: `ORACLE_BLOCK_TIME=0`
- Testnet with different cadence: `ORACLE_BLOCK_TIME=60`

`BlockTime=0` disables the periodic heartbeat ticker. Real checkpoint,
finality, and rollup submissions already commit immediately regardless (see
`Oracle.commitAuditMMR`). The checkpoint dispute window is wall-clock based
(`registry.DefaultProofWindow` and `CheckpointRecord.FinalBy`), not
block-height based.
