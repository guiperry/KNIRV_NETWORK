# ledger-leaves-rewrite: operator runbook

`ledger-leaves-rewrite` is a one-time, operator-run command for a KNIRVORACLE state
log (`state_log.json`). It builds the leaf-hash list (`state_log.json.leaves`) from
the records in the log, and it can cut a torn final line out of the log. It is never
called at startup. Dry run is the default: without `-dry-run=false` it prints the plan
and writes nothing.

Stop the node before any run that writes. The tool takes no lock. It only detects a
change to the state log by size and modification time, and refuses if it sees one.

## When to use it

- The node reports the ledger as broken with `leaf list missing for N records`. The
  log was written before the leaf-hash list existed.
- The ledger opens but marks itself broken and refuses writes, with `state log ends in
  an undecodable line` (a torn write). Use `-truncate-torn-tail` as well. Whether the
  node also refuses to start is decided by `oracle.go`, which this patch does not
  change; read the startup log to see which happened. Whether the status endpoint shows
  `ledger_broken` depends on the PI_R2 `oracle.go` status patch; without it, read the
  startup log.
- The final record of the log has no newline at its end (a crash after the record
  bytes but before the `\n`). This is not a torn write and needs no flag. The record
  is complete and loads normally. Before the next append the ledger writes a newline
  first, in the same write, so the new record stays on its own line. If the dry run
  reports no torn tail for such a log, that is correct and nothing needs cutting. The
  flag never removes a complete record, with or without its newline.
- The node reports the ledger as broken with `leaf list entry ... does not match` or
  `leaf list has N entries for M records`, after a crash. See the section below.

## Steps

1. Stop the node.
2. Dry run, to see the plan:
   `ledger-leaves-rewrite -log <path/to/state_log.json>`
   If a leaf list already exists, the dry run refuses and says so. That is expected.
   To see the plan for a replacement, add `-force`.
3. If the dry run reports a torn tail, add `-truncate-torn-tail` to the dry run and
   read the planned cut.
4. Run for real: add `-dry-run=false` (and `-force` if a list exists, and
   `-truncate-torn-tail` if there is a torn tail).
5. The tool prints each backup it made and reports that the ledger reopens clean.
6. Start the node. Confirm the ledger is clean. Whether `ledger_broken` in
   `GET /oracle/v3/status` reports this depends on the PI_R2 `oracle.go` status patch
   being applied. Without that patch the status endpoint does not show it, so check
   the node's startup log for the ledger check result instead.

## What the tool writes, and backups

- `<log>.pre-truncate-torn-<UTC stamp>`: a byte-for-byte copy of the state log made
  before the torn line is cut. Written only when the cut is made. The tool refuses if
  this copy cannot be written, or if it does not match the log, and then cuts nothing.
- `<log>.pre-leafrewrite-<UTC stamp>`: a copy of the state log as it was when the
  rebuild ran.
- `<log>.leaves.pre-leafrewrite-<UTC stamp>`: the previous leaf list, when `-force`
  replaces one. A zero-byte list is backed up the same way.
- `<log>.leaves`: the new leaf list, written atomically (temporary file, fsync,
  rename, directory fsync).

The tool never deletes a backup. Keep them until the ledger has been checked.

## Refusals (none of these writes anything)

- A leaf list already exists, including a zero-byte one: use `-force`.
- The state log fails verification (hash, hash chain or batch checksum): it is never
  repaired. Escalate it; do not edit the log by hand.
- The state log ends in a torn line and `-truncate-torn-tail` was not given.
- A backup target name is already taken.
- The state log changed while the tool was running (the node was probably running).

## The "broken" status after a crash is not necessarily corruption

A crash between the log fsync and the leaf-list write leaves the log with one record
more than the list. That record is durable. The log is correct; the list is behind.
The startup check still compares the two, and the ledger is marked degraded. With the
PI_R2 `oracle.go` status patch applied, status shows `ledger_broken=true`; without it,
check the startup log. Do not treat this as tampering.

To clear it:

1. Stop the node.
2. `ledger-leaves-rewrite -log <path> -force`. This is a dry run. Confirm that the
   verification passes and the planned list has one line per record in the log.
3. `ledger-leaves-rewrite -log <path> -force -dry-run=false`.
4. Start the node and check `ledger_broken`.

Restarting the node does not clear this by itself. The list is rebuilt from the log,
which is the authoritative record, not the other way round.
