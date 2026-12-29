# Fresh genesis: 1 trillion NRN cap (testnet and production)

Card T-932 · OQ-1321 B (new genesis, testnet and production) · OQ-1345 (owner: nobody holds tokens on
production, reset both networks now, no timing delay, no user notice).

**Owner-only.** Workers never run `reset` on a live host. Workers write and test the script; the owner runs it.

## What changes

- Configured genesis cap: `1,000,000,000,000 NRN` = `1000000000000000000000000000000` base units (18 decimals),
  set in `KNIRV_NETWORK/packages/KNIRVORACLE/internal/oracle/oracle.go` (`defaultMaxSupplyWholeNRN`).
- Stale-cap guard: on start, `initLedger` compares the ledger's genesis `max_supply` with the configured cap.
  A mismatch marks the Oracle **degraded** and logs `STALE SUPPLY CAP`. The ledger is not silently accepted.
- Issued-versus-burned: `cmd/supplyreport` prints `genesis`, `minted`, `issued`, `burned`, `explicit_burns`,
  `other_burns` (capture/settle burns), `current`, plus every non-genesis balance.

## Steps

1. **Stop** the Oracle / backend_server processes on both hosts. The reset script refuses while they run.
2. **Precheck, read-only, both networks.** Nothing is written.

   ```bash
   export ORACLE_DATA_DIR_TESTNET=/path/to/testnet/oracle
   export ORACLE_DATA_DIR_PRODUCTION=/path/to/production/oracle
   scripts/fresh-genesis.sh precheck --network both
   ```

   Read each JSON block:
   - `non_genesis_holders` must be `0` (owner: nobody holds tokens). Any balance blocks reset (exit 2).
   - `torn_tail` must be `false`.
   - `cap_ok` is expected to be `false` on the old ledgers (exit 3). That is the stale cap this reset fixes.
   - Combined exit code with `--network both`: the most severe wins; blocking 2 beats stale cap 3, and read error 1 is ranked above 3.
3. **Reset, both networks, testnet then production.**

   ```bash
   scripts/fresh-genesis.sh reset --network both --yes-i-am-the-owner
   ```

   Each network's ledger files move to `<data dir>.backup-<time>-<network>`. Nothing is deleted.
   Undo: stop the node, move the files back from the backup.
4. **Start each node** with the new Oracle build. The genesis is written on first start with the 1 trillion cap.
5. **Verify** on each network:

   ```bash
   scripts/fresh-genesis.sh precheck --network testnet
   scripts/fresh-genesis.sh precheck --network production
   ```

   Expected: exit 0, `cap_ok: true`, `issued` = `genesis` (no mints yet), `burned: "0"`, no non-genesis holders.

## Notes

- Registration files `chain_registry.json` and `authority_state.json` are not ledger state and stay in place
  (same as `scripts/testnet-fresh-genesis.sh`).
- `scripts/testnet-fresh-genesis.sh` is the owner's untracked testnet-only helper. This runbook supersedes it
  for the cap reset; it is left untouched.
- The `FILES` list in `scripts/fresh-genesis.sh` mirrors `scripts/testnet-fresh-genesis.sh`; keep both in sync.
