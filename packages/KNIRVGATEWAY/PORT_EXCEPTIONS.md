# Port exceptions (allowed non-gateway listeners)

Rule: nothing in KNIRV is exposed publicly except through an internal Unix socket behind
KNIRVGATEWAY. The listeners below are the recorded exceptions. Each one has a one-line
`PORT EXCEPTION` comment at its listener site. Owner decisions dated 2026-11-29. Audit numbering
in `orch/port_audit_2026-11-29.md` is one lower for all three owner items: audit Q356 = owner Q357
(gateway), audit Q357 = owner Q358 (Xion P2P), audit Q358 = owner Q359 (LAN).

The machine-checked copy of section A is the allow-list table `PortExceptionAllowList` in
`internal/config/exception_allowlist.go`. `internal/config/exception_allowlist_test.go` fails when a
public bind literal appears outside it or when a default public port is missing from it. The
public relay answers no HTTP: a request line gets the plain-text `ERROR:` protocol reply
(`internal/tunnel/relay_http_removed_test.go`).

Tunnel control and tunnel public relay stay enabled.

## A. KNIRVGATEWAY allowed exceptions (owner Q357)

These cannot run over a Unix socket (TURN, STUN, DHT are not HTTP), so they are allowed as
gateway-owned exceptions.

| Service | Port / proto | Bind | File:line | Owner decision |
|---|---|---|---|---|
| TURN UDP relay | 3478/udp (`TURN_SERVER_UDP_PORT`) | `0.0.0.0` | `internal/turnserver/server.go:38` (comment added) | Allowed exception |
| TURN TCP relay | 3479/tcp (`TURN_SERVER_TCP_PORT`) | `0.0.0.0` | `internal/turnserver/server.go:43` (comment added) | Allowed exception |
| Tunnel STUN | 13005/udp | `:port` (all interfaces) | `internal/tunnel/stun.go:34` (comment added) | Allowed exception |
| Tunnel control | 13003/tcp (launcher; 3003 standalone) | `:port` (all interfaces) | `internal/tunnel/control.go:52` (comment added) | Allowed exception. Stays enabled |
| Tunnel public relay | 13004/tcp | `:port` (all interfaces) | `internal/tunnel/relay.go:48` (comment added) | Allowed exception. Stays enabled |
| DHT libp2p | `DHT_PORT` (default 0 = auto-select) on tcp | `/ip4/0.0.0.0`, `/ip6/::` | `internal/dht/options_prod.go:15-18` (comment added) | Allowed exception |
| DHT port probe | auto-select range (`findOpenPort`, from 9001) | `:port` (closed immediately) | `internal/dht/manager.go:1340` (comment added) | Allowed exception |
| STUN NAT probe (client) | ephemeral UDP, closed after each probe | `:localPort` (all interfaces, outbound probe) | `internal/installer/stun_client.go:112-117` | Allowed client-side exception. Accepted per the owner pattern (DIRECT_GwxBindGuard2). Not a listener that serves traffic |

Not listed here: the TURN HTTP API on `:3476` (`turnserver/server.go`) is removed from the
working tree by the PortTurnMint unit. The gateway's main ingress `:8080`
(`internal/server/server.go`) is the sanctioned ingress, not an exception.

Open (not part of this file): the DHT port is still random today. Pinning it via `DHT_PORT` is the
owner's Q357 recommendation and is not done here.

## B. Xion (owner Q358): CometBFT P2P inbound 26656 stays

- Xion P2P inbound `26656/tcp` is an allowed exception. Full-node inbound P2P stays.
- Source: `KNIRV_CORP/packages/server/full_source/internal/launcher/launcher.go:566-567`
  (`xiond start` passes `--rpc.laddr tcp://127.0.0.1:26657` but no `--p2p.laddr`, so CometBFT
  binds its default `tcp://0.0.0.0:26656`).
- Verified read-only on 2026-11-29: no uncommitted or committed change sets a loopback
  `p2p.laddr`, and no config.toml write touches `[p2p]`. Nothing was undone.
- The Q317 removal of the 26656 listen (Oracle and KNIRVCHAIN libp2p) is not restored.
- Xion RPC `127.0.0.1:26657`, REST `127.0.0.1:1317` and gRPC `127.0.0.1:9091` remain loopback.

## C. LAN exception (owner Q359 per the brief; audit Q358)

Device-side services on the ASIC LAN. Owner recommendation: keep as LAN exception, bind to the
specific LAN IP, and document in the operator guide. The PortLanBind unit changes this code.

| Service | Port / proto | Bind | File:line | Status |
|---|---|---|---|---|
| hasher-server gRPC (on the ASIC device) | 8888/tcp (`-port`) | `0.0.0.0` | `KNIRV_NETWORK/packages/KNIRVMODELS/cmd/driver/hasher-server/main.go:35, 436-438` | LAN exception, see PortLanBind |
| Stratum pool (CGMiner) | caller-set port | `bindIP` (prod passes a LAN IP) | `KNIRV_NETWORK/packages/KNIRVMODELS/internal/driver/device/stratum_server.go:256-257` | LAN exception, see PortLanBind |

## D. Not exceptions, recorded for the same audit

- IPFS Kubo swarm (4001 tcp/udp by default) must be loopback. It is not an exception. The fix is
  tracked in the PortIpfsFix unit and is not changed by this file.
- Q360 (host-level docker services on `0.0.0.0`: ragflow Redis 6379, MySQL 5455, ES 1200,
  MinIO 9000-9001, anisette 6969) is an owner action on the host, not a KNIRV listener.
